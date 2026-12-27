// K8s 资源端点封装。映射到 controller/router.go 中已注册的真实路由。
import { apiGet, apiSend, rawGet } from './client'
import { withAuthTicket } from './auth'
import type {
  ConfigMap,
  CronJob,
  Deployment,
  DaemonSet,
  EventItem,
  Job,
  Ingress,
  JobDetail,
  ListResp,
  Namespace,
  NodeDetail,
  NodeMetric,
  PersistentVolume,
  PersistentVolumeClaim,
  PVCDetail,
  HpaView,
  Pod,
  PodMetric,
  ResourceCounts,
  RevisionInfo,
  SecretInfo,
  Service,
  ServiceDetail,
  StatefulSet,
  StorageClassInfo,
  Taint,
  ArthasVersion,
  ArthasUploadProgress,
  ArthasUploadDone,
  DumpRecord,
  TriggerDumpResponse,
  DumpConfig,
  AutoDumpStatus,
  AutoDumpStats,
  VmNodeRangePoint,
  VmNodeUsage,
  VmWorkloadRangePoint,
  KeywordExprNode,
  LogContextCursorDir,
  LogContextResponse,
  LogEntry,
  OverviewSummary,
  VeleroLocationSummary,
  VeleroScheduleSummary,
  VeleroBackupSummary,
  VeleroRestoreSummary,
} from './types'

export interface Ctx {
  cluster?: string
  namespace?: string
}

// GET /api/k8s/overview/summary → { data: OverviewSummary }
// 总览大盘态势带：六个分项服务端聚合 + 分项 TTL 缓存 + 分项独立降级。
// 前端只需一个请求即可点亮首屏，且 ClickHouse/VM 压力与看页人数解耦。
export const getOverviewSummary = (cluster?: string) => apiGet<OverviewSummary>('/overview/summary', { cluster })

// GET /api/k8s/version → { data: "v1.29.4" }
export const getVersion = (cluster?: string) => apiGet<string>('/version', { cluster })

// GET /api/k8s/clusters → { data: string[] }（已注册集群名）
export const getClusters = () => apiGet<string[]>('/clusters')

// GET /api/k8s/allres → { data: { Nodes, Pods, ... } }
export const getResourceCounts = (cluster?: string) =>
  apiGet<ResourceCounts>('/allres', { cluster })

// GET /api/k8s/node/list → { nodes: string[] }（仅返回可调度节点，已过滤带污点节点；非标准信封）
// 专供「节点亲和」调度选择器使用——只列可落 Pod 的节点。
export const getNodes = (cluster?: string) => apiGet<{ nodes: string[] }>('/node/list', { cluster })

// GET /api/k8s/node/all → { data: { items: Node[], total } }
// 全部节点（含带污点/已隔离节点），供「节点」管理页展示完整节点清单。
export const getAllNodes = (cluster?: string) =>
  apiGet<ListResp<NodeDetail>>('/node/all', { cluster })

// ===== 节点写操作 =====
// POST /api/k8s/node/cordon —— 隔离(true)/恢复调度(false)
export const cordonNode = (nodeName: string, unschedulable: boolean, cluster?: string) =>
  apiSend<{ unschedulable: boolean }>('POST', '/node/cordon', { node_name: nodeName, unschedulable, cluster })

// POST /api/k8s/node/drain —— 排水（cordon + 驱逐非 DaemonSet Pod）
export const drainNode = (nodeName: string, cluster?: string) =>
  apiSend<{ evicted: number; skipped: number }>('POST', '/node/drain', { node_name: nodeName, cluster })

// POST /api/k8s/node/labels —— 用完整标签集覆盖
export const updateNodeLabels = (nodeName: string, labels: Record<string, string>, cluster?: string) =>
  apiSend<Record<string, string>>('POST', '/node/labels', { node_name: nodeName, labels, cluster })

// POST /api/k8s/node/taints/set —— 用完整污点集覆盖
export const updateNodeTaints = (
  nodeName: string,
  taints: { key: string; value: string; effect: string }[],
  cluster?: string,
) => apiSend<unknown>('POST', '/node/taints/set', { node_name: nodeName, taints, cluster })

// POST /api/k8s/node/yaml —— 以 YAML 覆盖更新节点
export const applyNodeYaml = (nodeName: string, yaml: string, cluster?: string) =>
  apiSend<{ name: string }>('POST', '/node/yaml', { node_name: nodeName, yaml, cluster })

// GET /api/k8s/node/taints → { data: Taint[] }
export const getNodeTaints = (nodeName: string, cluster?: string) =>
  apiGet<Taint[]>('/node/taints', { node_name: nodeName, cluster })

// ===== 节点退役 =====
// 永久 NoSchedule 污点（kubea.io/retired=true）+ 按名单命令式驱逐 + 钉死负载补容忍。
// 全流程只改 Node 的 spec.taints，绝不删除节点；不提供解除污点入口（退役永存）。
export type RetirePinnedAction = 'add_toleration' | 'evict' | 'skip'

export interface RetirePodItem {
  namespace: string
  name: string
  reason?: string
  owner_kind?: string
  owner_name?: string
  toleration_present?: boolean
  default_action?: RetirePinnedAction
  warnings?: string[]
}

// POST /api/k8s/node/retire/preview → { data: RetirePlan }
export interface RetirePlan {
  node_name: string
  taint_present: boolean
  evict: RetirePodItem[]
  keep: RetirePodItem[]
  pinned: RetirePodItem[]
  manual: RetirePodItem[]
  warnings: string[]
}

// POST /api/k8s/node/retire/execute → { data: RetireExecuteResult }
export interface RetireExecuteResult {
  node_name: string
  taint_ensured: boolean
  tolerations_added: string[]
  evicted: string[]
  failed: { pod: string; reason: string }[]
  skipped: string[]
}

// GET /api/k8s/node/retire/status → { data: RetireStatus }
export interface RetireStatus {
  node_name: string
  taint_present: boolean
  remaining_evictable: RetirePodItem[]
  pinned: RetirePodItem[]
  manual: RetirePodItem[]
}

// 生成退役计划（将驱逐/将保留/钉死/人工处理 四组 + 预警）
export const retireNodePreview = (nodeName: string, cluster?: string) =>
  apiSend<RetirePlan>('POST', '/node/retire/preview', { node_name: nodeName, cluster })

// 执行退役：evict=true 立即驱逐业务 Pod；false 仅打污点+补容忍（Pod 重建后离开）
export const retireNodeExecute = (
  nodeName: string,
  opts: { evict: boolean; force?: boolean; pinned_overrides?: { namespace: string; pod: string; action: RetirePinnedAction }[] },
  cluster?: string,
) => apiSend<RetireExecuteResult>('POST', '/node/retire/execute', { node_name: nodeName, cluster, ...opts })

// 派生退役状态：污点在位/残留业务 Pod/钉死 Pod 容忍覆盖度
export const getRetireNodeStatus = (nodeName: string, cluster?: string) =>
  apiGet<RetireStatus>('/node/retire/status', { node_name: nodeName, cluster })

// GET /api/k8s/deployments → { data: { items, total } }
export const getDeployments = (ctx: Ctx, filterName = '', page = 1, limit = 100) =>
  apiGet<ListResp<Deployment>>('/deployments', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

export const getStatefulSets = (ctx: Ctx, filterName = '', page = 1, limit = 100) =>
  apiGet<ListResp<StatefulSet>>('/statefulsets', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

export const getDaemonSets = (ctx: Ctx, filterName = '', page = 1, limit = 100) =>
  apiGet<ListResp<DaemonSet>>('/daemonsets', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

export interface PodQueryOptions {
  nodeName?: string
  sortBy?: 'cpu' | 'memory'
  sortOrder?: 'asc' | 'desc'
}

export const getPods = (ctx: Ctx, filterName = '', page = 1, limit = 100, opts?: PodQueryOptions) =>
  apiGet<ListResp<Pod>>('/pods', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    node_name: opts?.nodeName,
    sort_by: opts?.sortBy,
    sort_order: opts?.sortOrder,
    page,
    limit,
  })

// GET /api/k8s/pod/metrics → { data: PodMetric[] }（需集群安装 metrics-server，否则报错由调用方降级）
export const getPodMetrics = (ctx: Ctx) =>
  apiGet<PodMetric[]>('/pod/metrics', { cluster: ctx.cluster, namespace: ctx.namespace })

// GET /api/k8s/jobs → { data: { items, total } }
export const getJobs = (ctx: Ctx, filterName = '', page = 1, limit = 100) =>
  apiGet<ListResp<Job>>('/jobs', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

// GET /api/k8s/cronjobs → { data: { items, total } }
export const getCronJobs = (ctx: Ctx, filterName = '', page = 1, limit = 100) =>
  apiGet<ListResp<CronJob>>('/cronjobs', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

// ===== Job / CronJob 详情与写操作 =====
// GET /api/k8s/job/detail → 原始 batch/v1 Job 对象
export const getJobDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<JobDetail>('/job/detail', { job_name: name, namespace, cluster })

// POST /api/k8s/job/trigger —— 以该 Job 为模板立即重跑（新建 Job），返回新 Job 名
export const triggerJob = (name: string, namespace: string, cluster?: string) =>
  apiSend<{ name: string }>('POST', '/job/trigger', { job_name: name, namespace, cluster })

// DELETE /api/k8s/job/del
export const deleteJob = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/job/del', { job_name: name, namespace, cluster })

// POST /api/k8s/cronjob/suspend —— 暂停(true)/恢复(false) 调度
export const suspendCronJob = (name: string, suspend: boolean, namespace: string, cluster?: string) =>
  apiSend<unknown>('POST', '/cronjob/suspend', { cronjob_name: name, suspend, namespace, cluster })

// POST /api/k8s/cronjob/trigger —— 按 jobTemplate 立即触发一次，返回新 Job 名
export const triggerCronJob = (name: string, namespace: string, cluster?: string) =>
  apiSend<{ name: string }>('POST', '/cronjob/trigger', { cronjob_name: name, namespace, cluster })

// DELETE /api/k8s/cronjob/del —— 不删除其已创建的 Job/Pod
export const deleteCronJob = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/cronjob/del', { cronjob_name: name, namespace, cluster })

// ===== 工作负载详情（返回原始 client-go 对象）=====
export const getDeploymentDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<unknown>('/deployment/detail', { deployment_name: name, namespace, cluster })
export const getStatefulSetDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<unknown>('/statefulset/detail', { statefulset_name: name, namespace, cluster })
export const getDaemonSetDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<unknown>('/daemonset/detail', { daemonset_name: name, namespace, cluster })
export const getPodDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<unknown>('/pod/detail', { pod_name: name, namespace, cluster })

// GET /api/k8s/pod/log → { data: "<logs>" }；opts.previous（崩溃前容器日志）/ opts.tailLines（尾部行数）可选，不传行为不变
export const getPodLog = (
  podName: string,
  container: string,
  namespace: string,
  cluster?: string,
  opts?: { previous?: boolean; tailLines?: number },
) =>
  apiGet<string>('/pod/log', {
    pod_name: podName,
    container_name: container,
    namespace,
    cluster,
    previous: opts?.previous ? 'true' : undefined,
    tail_lines: opts?.tailLines,
  })

// ===== 工作负载写操作（复用现有后端接口）=====
// POST /api/k8s/deployment/scale (JSON)
export const scaleDeployment = (name: string, scaleNum: number, namespace: string, cluster?: string) =>
  apiSend<unknown>('POST', '/deployment/scale', { deployment_name: name, scale_num: scaleNum, namespace, cluster })
// POST /api/k8s/deployment/restart (JSON) —— 滚动重启
export const restartDeployment = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('POST', '/deployment/restart', { deployment_name: name, namespace, cluster })
// POST /api/k8s/workload/scale (JSON) —— 通用工作负载扩缩容（deployment / statefulset）
export const scaleWorkload = (
  kind: 'deployment' | 'statefulset',
  name: string,
  replicas: number,
  namespace: string,
  cluster?: string,
) => apiSend<{ replicas: number }>('POST', '/workload/scale', { kind, name, replicas, namespace, cluster })
// POST /api/k8s/workload/restart (JSON) —— 通用工作负载滚动重启（deployment / statefulset / daemonset）
export const restartWorkload = (
  kind: 'deployment' | 'statefulset' | 'daemonset',
  name: string,
  namespace: string,
  cluster?: string,
) => apiSend<unknown>('POST', '/workload/restart', { kind, name, namespace, cluster })
// ===== Deployment HPA =====
export const getHpa = (name: string, namespace: string, cluster?: string) =>
  apiGet<HpaView>('/deployment/hpa', { name, namespace, cluster })
export const applyHpa = (
  name: string,
  namespace: string,
  v: { minReplicas: number; maxReplicas: number; targetCpu: number; targetMemory: number },
  cluster?: string,
) => apiSend<unknown>('POST', '/deployment/hpa', { name, namespace, cluster, ...v })
export const deleteHpa = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('POST', '/deployment/hpa/delete', { name, namespace, cluster })

// GET /api/k8s/deployment/revisions —— Deployment 版本历史
export const getDeploymentRevisions = (name: string, namespace: string, cluster?: string) =>
  apiGet<ListResp<RevisionInfo>>('/deployment/revisions', { name, namespace, cluster })
// POST /api/k8s/deployment/rollback —— 回滚到指定 revision
export const rollbackDeployment = (name: string, namespace: string, revision: number, cluster?: string) =>
  apiSend<unknown>('POST', '/deployment/rollback', { name, namespace, revision, cluster })

// POST /api/k8s/workload/yaml —— 以 YAML 覆盖更新工作负载（deployment/statefulset/daemonset）
export const applyWorkloadYaml = (kind: string, name: string, namespace: string, yamlText: string, cluster?: string) =>
  apiSend<{ name: string }>('POST', '/workload/yaml', { kind, name, namespace, yaml: yamlText, cluster })

// POST /api/k8s/deployment/create (JSON) —— 结构化创建 Deployment
export const createDeployment = (
  v: {
    name: string
    namespace: string
    replicas: number
    image: string
    label: Record<string, string>
    cpu: string
    memory: string
    container_port: number
    health_check: boolean
    health_path: string
    host_network?: boolean
    host_port?: boolean
    dns_policy?: string
  },
  cluster?: string,
) => apiSend<unknown>('POST', '/deployment/create', { ...v, cluster })

// POST /api/k8s/service/create (JSON) —— 结构化创建 Service
export const createService = (
  v: {
    name: string
    namespace: string
    type: string
    container_port: number
    port: number
    node_port: number
    label: Record<string, string>
  },
  cluster?: string,
) => apiSend<unknown>('POST', '/service/create', { ...v, cluster })

// POST /api/k8s/deployment/updateimage (form/query 绑定)
export const updateDeployImage = (name: string, imageTag: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('POST', '/deployment/updateimage', undefined, {
    deploymentName: name,
    imageTag,
    namespace,
    cluster,
  })

// ===== 工作负载删除（JSON body）=====
// POST /api/k8s/pod/del —— Pod 删除后由其控制器重建（如属于某个工作负载）
export const deletePod = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('POST', '/pod/del', { pod_name: name, namespace, cluster })

// ===== 通用 YAML apply / Secret 明文查看（第二期）=====
export interface ApplyResultItem {
  kind: string
  name: string
  namespace: string
  action: 'created' | 'updated' | 'failed'
  error?: string
}
// POST /api/k8s/apply —— 通用 YAML apply（多文档；存在即更新、不存在即创建）
export const applyYaml = (yaml: string, cluster?: string) =>
  apiSend<{ results: ApplyResultItem[] }>('POST', '/apply', { yaml, cluster })

// GET /api/k8s/secret/value —— Secret 明文查看（后端记审计日志；data 为 { 键: 明文 }）
export const getSecretValue = (name: string, namespace: string, cluster?: string) =>
  apiGet<Record<string, string>>('/secret/value', { secret_name: name, namespace, cluster })

// POST /api/k8s/deployment/del —— 级联删除其下所有 Pod
export const deleteDeployment = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('POST', '/deployment/del', { deployment_name: name, namespace, cluster })
// DELETE /api/k8s/statefulset/del
export const deleteStatefulSet = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/statefulset/del', { statefulset_name: name, namespace, cluster })
// DELETE /api/k8s/daemonset/del
export const deleteDaemonSet = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/daemonset/del', { daemonset_name: name, namespace, cluster })

export const getConfigMaps = (ctx: Ctx, filterName = '', page = 1, limit = 100) =>
  apiGet<ListResp<ConfigMap>>('/configmaps', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

// GET /api/k8s/configmap/detail → { data: ConfigMap }
export const getConfigMapDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<ConfigMap>('/configmap/detail', { configmap_name: name, namespace, cluster })

// PUT /api/k8s/configmap/update —— content 为完整 ConfigMap 对象的 JSON 字符串
export const updateConfigMap = (namespace: string, content: string, cluster?: string) =>
  apiSend<unknown>('PUT', '/configmap/update', { namespace, content, cluster })

// DELETE /api/k8s/configmap/del
export const deleteConfigMap = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/configmap/del', { configmap_name: name, namespace, cluster })

// GET /api/k8s/storageclasses → { data: StorageClassInfo[] }
export const getStorageClasses = (cluster?: string) =>
  apiGet<StorageClassInfo[]>('/storageclasses', { cluster })

// POST /api/k8s/storageclasses/default —— 设为唯一默认 StorageClass
export const setDefaultStorageClass = (name: string, cluster?: string) =>
  apiSend<unknown>('POST', '/storageclasses/default', { name, cluster })

// GET /api/k8s/ingress → { data: boolean }（仅返回命名空间是否存在 ingress，非列表）
export const checkIngress = (ctx: Ctx) =>
  apiGet<boolean>('/ingress', { cluster: ctx.cluster, namespace: ctx.namespace })

export interface DiskPartitionUsage {
  mountpoint: string
  device: string
  fstype: string
  totalBytes: number
  usedBytes: number
  availBytes: number
  totalGB: number
  usedGB: number
  availGB: number
  usagePercent: number
}

export interface HostDiskUsage {
  ip: string
  instance: string
  maxUsagePercent: number
  partitions: DiskPartitionUsage[]
}

export interface DiskUsageResp {
  totalHosts: number
  totalPartitions: number
  hosts: HostDiskUsage[]
}

// --- 节点 CPU/内存/磁盘（vm 接口为 victoria-metrics 查询，集群级）---
export const getCpuUsage = (cluster?: string) => apiGet<unknown>('/vm/getcpu', { cluster })
export const getMemoryUsage = (cluster?: string) => apiGet<unknown>('/vm/getmemory', { cluster })
export const getDiskUsage = (cluster?: string, ip?: string) =>
  apiGet<DiskUsageResp>('/vm/getdisk', { cluster, ip })

// ===== 后端新增的只读列表接口 =====

// GET /api/k8s/services → { data:{items,total} }
export const getServices = (ctx: Ctx, filterName = '', page = 1, limit = 200) =>
  apiGet<ListResp<Service>>('/services', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

// GET /api/k8s/service/detail → { service: 原始对象, endpoints: 原始 Endpoints 或 null }
export const getServiceDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<ServiceDetail>('/service/detail', { service_name: name, namespace, cluster })

// DELETE /api/k8s/service/del
export const deleteService = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/service/del', { service_name: name, namespace, cluster })

// GET /api/k8s/ingresses → { data:{items,total} }（明细列表，区别于旧的布尔 /ingress）
export const getIngresses = (ctx: Ctx, filterName = '', page = 1, limit = 200) =>
  apiGet<ListResp<Ingress>>('/ingresses', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

// GET /api/k8s/ingress/detail → 原始 Ingress 对象
export const getIngressDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<Ingress>('/ingress/detail', { ingress_name: name, namespace, cluster })

// DELETE /api/k8s/ingress/del
export const deleteIngress = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/ingress/del', { ingress_name: name, namespace, cluster })
// GET /api/k8s/secrets → { data:{items,total} }（脱敏：items 为 SecretInfo，无 value）
export const getSecrets = (ctx: Ctx, filterName = '', page = 1, limit = 200) =>
  apiGet<ListResp<SecretInfo>>('/secrets', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

// GET /api/k8s/secret/detail → { data: SecretInfo }（脱敏：无 value，同 getSecrets）
export const getSecretDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<SecretInfo>('/secret/detail', { secret_name: name, namespace, cluster })

// PUT /api/k8s/secret/update —— 更新 Secret 键值（明文传入，后端记录审计并写入）
export const updateSecret = (name: string, namespace: string, data: Record<string, string>, cluster?: string) =>
  apiSend<unknown>('PUT', '/secret/update', { secret_name: name, namespace, data, cluster })

// DELETE /api/k8s/secret/del
export const deleteSecret = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/secret/del', { secret_name: name, namespace, cluster })

// GET /api/k8s/pv → { data:{items,total} }（集群级）
export const getPVs = (cluster?: string, filterName = '', page = 1, limit = 200) =>
  apiGet<ListResp<PersistentVolume>>('/pv', { cluster, filter_name: filterName, page, limit })

// GET /api/k8s/pv/detail → 原始 PV 对象
export const getPVDetail = (name: string, cluster?: string) =>
  apiGet<PersistentVolume>('/pv/detail', { pv_name: name, cluster })

// DELETE /api/k8s/pv/del（Bound 状态禁止删除）
export const deletePV = (name: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/pv/del', { pv_name: name, cluster })

// GET /api/k8s/pvc → { data:{items,total} }（按命名空间）
export const getPVCs = (ctx: Ctx, filterName = '', page = 1, limit = 200) =>
  apiGet<ListResp<PersistentVolumeClaim>>('/pvc', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
    page,
    limit,
  })

// GET /api/k8s/pvc/detail → { pvc, mountedPods }
export const getPVCDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<PVCDetail>('/pvc/detail', { pvc_name: name, namespace, cluster })

// DELETE /api/k8s/pvc/del
export const deletePVC = (name: string, namespace: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/pvc/del', { pvc_name: name, namespace, cluster })

// POST /api/k8s/pvc/expand —— 扩容 PVC（newStorage 如 "20Gi"）
export const expandPVC = (name: string, namespace: string, newStorage: string, cluster?: string) =>
  apiSend<unknown>('POST', '/pvc/expand', { pvc_name: name, namespace, storage: newStorage, cluster })

// GET /api/k8s/namespaces → { data:{items,total} }
export const getNamespaces = (cluster?: string) =>
  apiGet<ListResp<Namespace>>('/namespaces', { cluster, limit: 500 })

// POST /api/k8s/namespace/create —— labels 可选
export const createNamespace = (name: string, labels?: Record<string, string>, cluster?: string) =>
  apiSend<unknown>('POST', '/namespace/create', { name, labels, cluster })

// DELETE /api/k8s/namespace/del —— 级联删除命名空间内全部资源，不可恢复
export const deleteNamespace = (name: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/namespace/del', { name, cluster })

// GET /api/k8s/events → { data:{items,total} }（按最近时间倒序）
export const getEvents = (ctx: Ctx, limit = 50) =>
  apiGet<ListResp<EventItem>>('/events', { cluster: ctx.cluster, namespace: ctx.namespace, limit })

// ===== 日志查询（Loki / VictoriaLogs，后端按集群自动选择；未配置日志后端的集群返回错误 msg）=====
// GET /api/k8s/logs/query → { data: { entries, total } }；start/end 为 RFC3339Nano，limit 上限 1000
export const queryLogs = (
  ctx: { cluster?: string },
  f: {
    namespace?: string
    app?: string
    pod?: string
    container?: string
    keyword?: string
    keywordExpr?: KeywordExprNode | null
    exclude?: string
    excludes?: string[]
    start?: string
    end?: string
    limit?: number
  },
) =>
  apiGet<{ entries: LogEntry[]; total: number; message?: string }>('/logs/query', {
    cluster: ctx.cluster,
    namespace: f.namespace,
    app: f.app,
    pod: f.pod,
    container: f.container,
    keyword: f.keyword,
    keyword_expr: f.keywordExpr ? JSON.stringify(f.keywordExpr) : undefined,
    exclude: f.exclude,
    excludes: f.excludes && f.excludes.length > 0 ? JSON.stringify(f.excludes) : undefined,
    start: f.start,
    end: f.end,
    limit: f.limit,
  })

// GET /api/k8s/logs/context → { data: LogContextResponse }；按单 Pod/容器流精确拉取前后 N 行上下文
export const queryLogContext = (
  ctx: { cluster?: string },
  f: {
    namespace: string
    pod: string
    container?: string
    stream?: string
    anchor_ts: string
    anchor_msg?: string
    anchor_message?: string
    anchor_occurrence?: number
    before?: number
    after?: number
    cursor_dir?: LogContextCursorDir
    skip_at_cursor?: number
  },
) =>
  apiGet<LogContextResponse>('/logs/context', {
    cluster: ctx.cluster,
    namespace: f.namespace,
    pod: f.pod,
    container: f.container,
    stream: f.stream,
    anchor_ts: f.anchor_ts,
    anchor_message: f.anchor_message ?? f.anchor_msg,
    anchor_occurrence: f.anchor_occurrence && f.anchor_occurrence > 0 ? f.anchor_occurrence : undefined,
    before: f.before,
    after: f.after,
    cursor_dir: f.cursor_dir || undefined,
    skip_at_cursor: f.skip_at_cursor,
  })

// GET /api/k8s/node/detail → { data: node }
export const getNodeDetail = (nodeName: string, cluster?: string) =>
  apiGet<NodeDetail>('/node/detail', { node_name: nodeName, cluster })

// GET /api/k8s/node/metrics → { data: NodeMetric[] }（需 metrics-server）
export const getNodeMetrics = (cluster?: string) =>
  apiGet<NodeMetric[]>('/node/metrics', { cluster })

// ===== Pod 终端上传 Arthas =====
// GET /api/k8s/pod/arthas/versions → { data: ArthasVersion[] }（服务端预置包列表）
export const listArthasVersions = (cluster?: string) =>
  apiGet<ArthasVersion[]>('/pod/arthas/versions', { cluster })

export interface ArthasUploadParams {
  cluster: string
  namespace: string
  podName: string
  container: string
  version: string
  targetDir: string
}

export interface ArthasUploadHandlers {
  onProgress?: (p: ArthasUploadProgress) => void
  onDone?: (d: ArthasUploadDone) => void
  onError?: (message: string) => void
}

// GET /api/k8s/pod/arthas/upload —— SSE 流，逐帧上报上传进度。返回 abort 函数。
export function uploadArthas(params: ArthasUploadParams, handlers: ArthasUploadHandlers): () => void {
  const usp = new URLSearchParams({
    cluster: params.cluster, namespace: params.namespace, pod_name: params.podName,
    container: params.container, version: params.version, target_dir: params.targetDir,
  })
  let settled = false
  let es: EventSource | null = null
  const close = () => { settled = true; es?.close() }
  void withAuthTicket(`/api/k8s/pod/arthas/upload?${usp.toString()}`)
    .then((url) => {
      if (settled) return
      es = new EventSource(url)
      es.addEventListener('progress', (e) => {
        try { handlers.onProgress?.(JSON.parse((e as MessageEvent).data)) } catch { /* 忽略坏帧 */ }
      })
      es.addEventListener('done', (e) => {
        try { handlers.onDone?.(JSON.parse((e as MessageEvent).data)) } catch { /* 忽略坏帧 */ }
        close()
      })
      es.addEventListener('error', (e) => {
        const data = (e as MessageEvent).data
        if (settled) return
        if (data) {
          try { handlers.onError?.(JSON.parse(data).message) } catch { handlers.onError?.('上传失败') }
        } else {
          handlers.onError?.('连接中断，上传未完成')
        }
        close()
      })
    })
    .catch((err) => {
      if (settled) return
      handlers.onError?.((err as Error)?.message || '上传鉴权失败')
      close()
    })
  return close
}

// ===== 稳定性保障：OOM Dump（内存诊断）=====
// 注意：这组接口返回 { code, msg, data } 信封，client.parse 会解包 data；
// 业务失败时后端仍以 200 + success:false 或 4xx/5xx + msg 返回，调用方按 try/catch 处理。

// POST /api/k8s/dump/trigger —— 手动触发堆内存转储（body: cluster/namespace/pod_name/container_name）
export const triggerDump = (v: { cluster: string; namespace: string; pod_name: string; container_name?: string }) =>
  apiSend<TriggerDumpResponse>('POST', '/dump/trigger', v)

// GET /api/k8s/dump/status?dump_id= → { data: DumpRecord }（record 不存在返回 404，轮询方需容忍）
export const getDumpStatus = (dumpId: string) =>
  apiGet<DumpRecord>('/dump/status', { dump_id: dumpId })

// GET /api/k8s/dump/records?namespace=&service_name= → { data: DumpRecord[] }（含 dump_type 来源字段）
export const listDumpRecords = (namespace?: string, serviceName?: string) =>
  apiGet<DumpRecord[]>('/dump/records', { namespace, service_name: serviceName })

// GET /api/k8s/dump/url?object_name=&expires= → { data: { url, expires } }（预签名下载链接）
export const getDumpPresignedURL = (objectName: string, expires = 60) =>
  apiGet<{ url: string; expires: number }>('/dump/url', { object_name: objectName, expires })

// GET /api/k8s/dump/download?object_name= —— 文件流，异步换取 30s 单次 ?ticket= 后供下载打开使用
export const dumpDownloadURL = (objectName: string) =>
  withAuthTicket(`/api/k8s/dump/download?object_name=${encodeURIComponent(objectName)}`)

// GET /api/k8s/dump/config → { data: DumpConfig }（MinIO 存储配置）
export const getDumpConfig = () => apiGet<DumpConfig>('/dump/config')

// GET /api/k8s/dump/test → 非标准信封：{ code, msg, success }（HTTP 恒 200，看 success）
export const testMinioConnection = () => apiGet<{ msg: string; success: boolean }>('/dump/test')

// POST /api/k8s/dump/cleanup → { data: { deleted } }（按保留天数清理过期文件）
export const cleanupDumps = () => apiSend<{ deleted: number }>('POST', '/dump/cleanup')

// GET /api/k8s/dump/autodump/status → { data: AutoDumpStatus }
export const getAutoDumpStatus = () => apiGet<AutoDumpStatus>('/dump/autodump/status')

// GET /api/k8s/dump/autodump/stats → { data: AutoDumpStats }
export const getAutoDumpStats = () => apiGet<AutoDumpStats>('/dump/autodump/stats')

// POST /api/k8s/dump/autodump/start —— 启动自动 OOM 监控
export const startAutoDump = () => apiSend<unknown>('POST', '/dump/autodump/start')

// POST /api/k8s/dump/autodump/stop —— 停止自动 OOM 监控
export const stopAutoDump = () => apiSend<unknown>('POST', '/dump/autodump/stop')

// POST /api/k8s/dump/autodump/test-loki —— 测试 Loki 连接（失败时 HTTP 500 + msg）
export const testLokiConnection = () => apiSend<unknown>('POST', '/dump/autodump/test-loki')

// GET /api/k8s/vm/node_range?cluster=&minutes=&step= → { data: { points: VmNodeRangePoint[] } }
// VM 不可用/无数据时返回 HTTP 错误，调用方按降级处理
export const getVmNodeRange = (cluster: string, minutes = 60, step = 60) =>
  apiGet<{ points: VmNodeRangePoint[] }>('/vm/node_range', { cluster, minutes, step })

// GET /api/k8s/vm/node_usage?cluster= → { data: VmNodeUsage[] }
export const getVmNodeUsage = (cluster?: string) => apiGet<VmNodeUsage[]>('/vm/node_usage', { cluster })

// GET /api/k8s/vm/workload_range → { data: { points: VmWorkloadRangePoint[] } }
export const getWorkloadRange = (
  namespace: string,
  kind: string,
  name: string,
  minutes = 60,
  step = 30,
  cluster?: string,
) =>
  apiGet<{ points: VmWorkloadRangePoint[] }>('/vm/workload_range', {
    namespace,
    kind,
    name,
    minutes,
    step,
    cluster,
  })

// ===== Velero 备份管理（CR 位于 KUBEA_VELERO_NAMESPACE，默认 middle）=====
// GET /api/k8s/velero/locations → { data: VeleroLocationSummary[] }（BSL 状态卡）
export const getVeleroLocations = (cluster?: string) =>
  apiGet<VeleroLocationSummary[]>('/velero/locations', { cluster })

// GET /api/k8s/velero/schedules → { data: VeleroScheduleSummary[] }
export const getVeleroSchedules = (cluster?: string) =>
  apiGet<VeleroScheduleSummary[]>('/velero/schedules', { cluster })

// GET /api/k8s/velero/schedule/detail?name= → 完整 Schedule CR 对象（map）
export const getVeleroScheduleDetail = (name: string, cluster?: string) =>
  apiGet<Record<string, unknown>>('/velero/schedule/detail', { name, cluster })

// POST /api/k8s/velero/schedule/create —— 创建备份策略（schedule 为 5 段 cron；storage_location 可选）
export const createVeleroSchedule = (
  v: {
    name: string
    schedule: string
    included_namespaces: string[]
    ttl_hours: number
    fs_backup: boolean
    storage_location?: string
  },
  cluster?: string,
) => apiSend<unknown>('POST', '/velero/schedule/create', { ...v, cluster })

// POST /api/k8s/velero/schedule/pause —— 暂停(true)/恢复(false) 调度
export const pauseVeleroSchedule = (name: string, paused: boolean, cluster?: string) =>
  apiSend<unknown>('POST', '/velero/schedule/pause', { name, paused, cluster })

// DELETE /api/k8s/velero/schedule/del —— 不删除其已产生的备份
export const deleteVeleroSchedule = (name: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/velero/schedule/del', { name, cluster })

// GET /api/k8s/velero/backups?schedule= → { data: VeleroBackupSummary[] }（schedule 可选，按来源策略过滤）
export const getVeleroBackups = (cluster?: string, schedule?: string) =>
  apiGet<VeleroBackupSummary[]>('/velero/backups', { cluster, schedule })

// GET /api/k8s/velero/backup/detail?name= → 完整 Backup CR 对象（map）
export const getVeleroBackupDetail = (name: string, cluster?: string) =>
  apiGet<Record<string, unknown>>('/velero/backup/detail', { name, cluster })

// GET /api/k8s/velero/backup/log?name= → { data: string }（日志文本）
export const getVeleroBackupLog = (name: string, cluster?: string) =>
  apiGet<string>('/velero/backup/log', { name, cluster })

// GET /api/k8s/velero/backup/contents?name= → { data: string }（资源清单文本）
export const getVeleroBackupContents = (name: string, cluster?: string) =>
  apiGet<string>('/velero/backup/contents', { name, cluster })

// POST /api/k8s/velero/backup/create —— 手动备份（名称后端自动生成 manual-<时间戳>），返回 { name }
export const createVeleroBackup = (
  v: {
    included_namespaces: string[]
    ttl_hours?: number
    fs_backup: boolean
  },
  cluster?: string,
) => apiSend<{ name: string }>('POST', '/velero/backup/create', { ...v, cluster })

// DELETE /api/k8s/velero/backup/del —— 创建 DeleteBackupRequest，存储数据由 velero 异步清理
export const deleteVeleroBackup = (name: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/velero/backup/del', { name, cluster })

// GET /api/k8s/velero/restores → { data: VeleroRestoreSummary[] }
export const getVeleroRestores = (cluster?: string) =>
  apiGet<VeleroRestoreSummary[]>('/velero/restores', { cluster })

// POST /api/k8s/velero/restore/create —— 从备份创建恢复任务，返回 { name }
// included_namespaces 留空 = 恢复整个备份；existing_resource_policy 仅支持 'update' 或省略（跳过已存在资源）
export const createVeleroRestore = (
  v: {
    backup_name: string
    included_namespaces?: string[]
    namespace_mapping?: Record<string, string>
    existing_resource_policy?: string
  },
  cluster?: string,
) => apiSend<{ name: string }>('POST', '/velero/restore/create', { ...v, cluster })

// DELETE /api/k8s/velero/restore/del —— 仅删除恢复记录 CR
export const deleteVeleroRestore = (name: string, cluster?: string) =>
  apiSend<unknown>('DELETE', '/velero/restore/del', { name, cluster })

// ===== 平台人工写操作与敏感读取统一审计 =====
export interface PlatformAuditEntry {
  ts: string; user_id?: string; actor: string; actor_type?: string; via_agent?: boolean
  session_id?: string; turn_id?: string; tool_use_id?: string; tool_name?: string
  client_ip: string; source_ip?: string; method: string; path: string; action: string
  cluster?: string; kind?: string; namespace?: string; name?: string
  status: number; duration_ms: number
}

export interface PlatformAuditListResp { total: number; items: PlatformAuditEntry[] }

// GET /api/audit/platform → { data: { total, items } }
export const fetchPlatformAuditLogs = (params: {
  actor?: string; source?: string; session_id?: string; cluster?: string
  keyword?: string; method?: string; kind?: string; page?: number; page_size?: number
}) => rawGet<PlatformAuditListResp>('/api/audit/platform', params)

// ===== Helm Release 管理 =====
export interface HelmReleaseSummary {
  name: string
  namespace: string
  revision: number
  status: string
  chart: string
  chartVersion: string
  appVersion: string
  updated: string
  description: string
}

export interface HelmControllerRef {
  kind: string
  apiVersion: string
  namespace: string
  name: string
  live: {
    exists: boolean
    replicas?: number
    readyReplicas?: number
    image?: string
  }
}

export interface HelmReleaseDetail extends HelmReleaseSummary {
  values: Record<string, unknown>
  config: Record<string, unknown>
  manifest: string
  notes: string
  history: HelmReleaseSummary[]
  controllers: HelmControllerRef[]
}

// GET /api/k8s/helm/releases → { data: { items, total } }
export const getHelmReleases = (ctx: Ctx, filterName = '') =>
  apiGet<ListResp<HelmReleaseSummary>>('/helm/releases', {
    cluster: ctx.cluster,
    namespace: ctx.namespace,
    filter_name: filterName,
  })

// GET /api/k8s/helm/release/detail → { data: HelmReleaseDetail }
export const getHelmReleaseDetail = (name: string, namespace: string, cluster?: string) =>
  apiGet<HelmReleaseDetail>('/helm/release/detail', { release_name: name, namespace, cluster })

// POST /api/k8s/helm/release/rollback
export const rollbackHelmRelease = (name: string, namespace: string, revision: number, cluster?: string) =>
  apiSend<unknown>('POST', '/helm/release/rollback', { release_name: name, namespace, revision, cluster })

// DELETE /api/k8s/helm/release/uninstall
export const uninstallHelmRelease = (name: string, namespace: string, cluster?: string) =>
  apiSend<{ removed: number }>('DELETE', '/helm/release/uninstall', { release_name: name, namespace, cluster })

// ===== 自定义资源（CRD / CR）=====

export const getCrds = (cluster?: string, namespace?: string) =>
  apiGet<import('./types').CrdSummary[]>('/crds', { cluster, namespace })

export const getCrdDetail = (crd: string, cluster?: string) =>
  apiGet<import('./types').CrdDetail>('/crds/detail', { crd, cluster })

export const getCrItems = (params: {
  crd: string
  cluster?: string
  namespace?: string
  keyword?: string
  status?: string
  page?: number
  limit?: number
}) => apiGet<import('./types').CrItemListResp>('/crds/items', params)

export const getCrItemDetail = (crd: string, name: string, namespace = '', cluster?: string) =>
  apiGet<import('./types').CrItemDetail>('/crds/item/detail', { crd, name, namespace, cluster })

export const createCrItem = (body: { crd: string; namespace?: string; yaml: string; cluster?: string }) =>
  apiSend<import('./types').CrItemSummary>('POST', '/crds/item/create', body)

export const updateCrItem = (body: {
  crd: string
  namespace?: string
  name: string
  yaml: string
  base_generation: number
  base_resource_version?: string
  cluster?: string
}) => apiSend<import('./types').CrItemSummary>('PUT', '/crds/item/update', body)

export const updateCrItemMetadata = (body: {
  crd: string
  namespace?: string
  name: string
  labels: Record<string, string>
  annotations: Record<string, string>
  cluster?: string
}) => apiSend<import('./types').CrItemSummary>('POST', '/crds/item/metadata', body)

export const deleteCrItem = (crd: string, name: string, namespace = '', cluster?: string) =>
  apiSend<null>('DELETE', '/crds/item/del', { crd, name, namespace, cluster })
