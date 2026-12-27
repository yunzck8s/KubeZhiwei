// 工作负载列表页的纯模型：Tab / 列 / 行 / 删除操作的常量与类型，状态分桶、状态胶囊与筛选（来自原 Workloads.tsx，无 antd，无组件）。
import type { ReactNode } from 'react'
import { deleteCronJob, deleteDaemonSet, deleteDeployment, deleteJob, deletePod, deleteStatefulSet } from '../../api/k8s'
import type { StatusPillItem } from '../../components/list'

export type TabKey = 'deployments' | 'statefulsets' | 'daemonsets' | 'pods' | 'jobs' | 'cronjobs'
// TabKey 取值即 URL 里的类型段（/workloads/pods），无需映射；同时充当非法值的白名单
export const LABEL: Record<TabKey, string> = {
  pods: 'Pods',
  deployments: 'Deployments',
  statefulsets: 'StatefulSets',
  daemonsets: 'DaemonSets',
  jobs: 'Jobs',
  cronjobs: 'CronJobs',
}

export const CREATE_META: Record<TabKey, { label: string; to: string }> = {
  deployments: { label: '新建 Deployment', to: '/workloads/create' },
  pods: { label: '新建 Pod', to: '/resources/create?kind=pod' },
  statefulsets: { label: '新建 StatefulSet', to: '/resources/create?kind=statefulset' },
  daemonsets: { label: '新建 DaemonSet', to: '/resources/create?kind=daemonset' },
  jobs: { label: '新建 Job', to: '/resources/create?kind=job' },
  cronjobs: { label: '新建 CronJob', to: '/resources/create?kind=cronjob' },
}

// 每个 Tab 的尾随列（前三列固定为 名称 / 命名空间 / 状态，「就绪」并入状态列）；「操作」列由渲染处统一追加，不列在此表。
// width 必须逐列给全：DataTable 在表格布局 fixed 下，不定宽的列会均分富余宽度，导致列虚胖、右侧列飘离内容；
// 这里除名称列外全部定宽，富余统一归名称列。
export interface TrailingCol {
  title: string
  width: number
  align?: 'right'
  sortKey?: 'cpu' | 'memory'
}
export const TRAILING_COLS: Record<TabKey, TrailingCol[]> = {
  deployments: [{ title: '镜像', width: 220 }, { title: '运行时长', width: 88, align: 'right' }],
  statefulsets: [{ title: '镜像', width: 220 }, { title: '运行时长', width: 88, align: 'right' }],
  daemonsets: [{ title: '镜像', width: 220 }, { title: '运行时长', width: 88, align: 'right' }],
  pods: [
    { title: 'CPU', width: 136, sortKey: 'cpu' },
    { title: '内存', width: 136, sortKey: 'memory' },
    { title: '镜像', width: 220 },
    { title: '运行时长', width: 88, align: 'right' },
  ],
  jobs: [
    { title: '完成数', width: 90, align: 'right' },
    { title: '时长', width: 100, align: 'right' },
    { title: '运行时长', width: 88, align: 'right' },
  ],
  cronjobs: [
    { title: '调度 (Cron)', width: 170 },
    { title: '上次调度', width: 110, align: 'right' },
    { title: '运行时长', width: 88, align: 'right' },
  ],
}

// 固定列宽度。名称列不定宽（吃满富余），只给保底值——它同时是 scroll.x 求和里的名称列份额。
// 本页名称列承载长 K8s 标识符，取保底 260px，宽屏自适应吸收全部富余空间，窄屏首尾保留中间省略。
export const NAME_MIN_WIDTH = 260
// 状态列要同时容纳相位与就绪数，且 podStatus 会返回 CrashLoopBackOff / ContainerCreating 这类长 reason
export const STATUS_WIDTH = 180
export const SELECT_WIDTH = 36

// kind 对应单元格样式：value = 等宽加粗，image = 镜像（取尾段 + 全名 Tooltip + 点击复制），muted = 次要小字，faint = 浅色
export interface Cell {
  /** 纯文本：Drawer 详情行等非富渲染场景使用 */
  text: string
  kind?: 'value' | 'image' | 'muted' | 'faint'
  /** 富渲染节点（如 CPU/内存占比彩条），存在时表格单元格优先渲染它 */
  node?: ReactNode
}

export interface Row {
  name: string
  namespace: string
  status: string
  ok: boolean
  /** 就绪副本数，并入状态列渲染；Jobs/CronJobs 无就绪语义，不设 */
  ready?: { ready: number; total: number }
  cells: Cell[]
  raw: unknown
}

export function firstImage(spec?: { template?: { spec?: { containers?: { image?: string }[] } } }): string {
  return spec?.template?.spec?.containers?.[0]?.image ?? '—'
}

// Tab → 详情页 kind（仅这些类型有详情页；CronJobs 用简易抽屉，Jobs 用完整详情抽屉）
export const DETAIL_KIND: Partial<Record<TabKey, string>> = {
  deployments: 'deployment',
  statefulsets: 'statefulset',
  daemonsets: 'daemonset',
  pods: 'pod',
}

// ===== 删除操作 =====
export type DelKind = 'deployment' | 'statefulset' | 'daemonset' | 'pod' | 'job' | 'cronjob'
export const DEL_KIND_LABEL: Record<DelKind, string> = { deployment: 'Deployment', statefulset: 'StatefulSet', daemonset: 'DaemonSet', pod: 'Pod', job: 'Job', cronjob: 'CronJob' }
export const DELETE_API: Record<DelKind, (name: string, namespace: string, cluster?: string) => Promise<unknown>> = {
  deployment: deleteDeployment,
  statefulset: deleteStatefulSet,
  daemonset: deleteDaemonSet,
  pod: deletePod,
  job: deleteJob,
  cronjob: deleteCronJob,
}
// 删除确认弹窗中的级联影响说明
export const DEL_IMPACT: Record<DelKind, string> = {
  deployment: '将级联删除其下所有 Pod',
  statefulset: '将级联删除其下所有 Pod',
  daemonset: '将级联删除其下所有 Pod',
  pod: '删除后由控制器重建（如属于某个工作负载）',
  job: '将级联删除其下所有 Pod',
  cronjob: '不会删除其已创建的 Job/Pod（已在运行的 Job 不受影响）',
}

// 行状态分桶：ok（健康/Running/Complete/活跃）、err（CrashLoop/Failed/OOM 等错误）、warn（Pending/未就绪/已暂停）
export function classifyRow(r: Row): 'ok' | 'warn' | 'err' {
  const fullyReady = !r.ready || r.ready.ready >= r.ready.total
  if (r.ok && fullyReady) return 'ok'
  if (!r.ok && /CrashLoopBackOff|Error|Failed|ImagePullBackOff|ErrImagePull|OOMKilled|Evicted|BackOff/i.test(r.status)) {
    return 'err'
  }
  return 'warn'
}

export function buildStatusPills(rows: Row[], tab: TabKey): StatusPillItem[] {
  let ok = 0, warn = 0, err = 0
  for (const r of rows) {
    const b = classifyRow(r)
    if (b === 'ok') ok++
    else if (b === 'err') err++
    else warn++
  }
  if (tab === 'pods') {
    return [
      { key: 'all', label: '全部', count: rows.length },
      { key: 'ok', label: 'Running', count: ok, tone: 'ok' },
      { key: 'warn', label: '未就绪', count: warn, tone: 'warn' },
      { key: 'err', label: '异常', count: err, tone: 'err' },
    ]
  }
  if (tab === 'cronjobs') {
    return [
      { key: 'all', label: '全部', count: rows.length },
      { key: 'ok', label: '活跃', count: ok, tone: 'ok' },
      { key: 'warn', label: '已暂停', count: warn + err, tone: 'warn' },
    ]
  }
  if (tab === 'jobs') {
    return [
      { key: 'all', label: '全部', count: rows.length },
      { key: 'ok', label: '正常', count: ok, tone: 'ok' },
      { key: 'warn', label: '进行中/异常', count: warn + err, tone: err > 0 ? 'err' : 'warn' },
    ]
  }
  return [
    { key: 'all', label: '全部', count: rows.length },
    { key: 'ok', label: '就绪', count: ok, tone: 'ok' },
    { key: 'warn', label: '未就绪', count: warn + err, tone: 'warn' },
  ]
}

export function filterRowsByStatus(rows: Row[], statusFilter: string, tab: TabKey): Row[] {
  if (statusFilter === 'all') return rows
  if (tab !== 'pods' && statusFilter === 'warn') {
    return rows.filter((r) => classifyRow(r) !== 'ok')
  }
  return rows.filter((r) => classifyRow(r) === statusFilter)
}
