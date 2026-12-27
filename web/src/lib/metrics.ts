// 资源水位、K8s 数量解析、主机占比与 Pod 指标排序公共库
import type { PodMetric } from '../api/types'
import { podSteadyStateContainers } from './pod.ts'

/** 水位配色。按上限/容量：≥90% 红（逼近限流/OOM/不可调度）、70–90% 橙、其余绿；
 *  按请求（Pod 未设 limits 时）：>150% 红（尺寸严重漂移）、100–150% 橙（Burstable 常见超用）、其余绿。
 *  节点页与工作负载页共用，保证同一水位在两处颜色一致。
 *  返回 CSS 变量以自动适配 CDS 2.0 明暗双模主题。 */
export function levelColor(pct: number, byLimit: boolean): string {
  if (byLimit) {
    if (pct >= 90) return 'var(--cds-error)'
    if (pct >= 70) return 'var(--cds-warning)'
    return 'var(--cds-success)'
  }
  if (pct > 150) return 'var(--cds-error)'
  if (pct > 100) return 'var(--cds-warning)'
  return 'var(--cds-success)'
}

/** CPU 用量格式化：不足 1 核按毫核显示（如 250m），≥1 核保留两位小数（如 1.25c） */
export function fmtCpu(milli: number): string {
  return milli < 1000 ? `${Math.round(milli)}m` : `${(milli / 1000).toFixed(2)}c`
}

/** 内存用量格式化：GiB / MiB */
export function fmtMemBytes(bytes: number): string {
  const gi = bytes / 1024 ** 3
  if (gi >= 1024) return `${(gi / 1024).toFixed(2)} TiB`
  if (gi >= 1) return `${gi.toFixed(1)} GiB`
  return `${Math.round(bytes / 1024 ** 2)} MiB`
}

/** K8s CPU 数量解析：支持 n（纳核）、u（微核）、m（毫核）、无后缀核数、k/K 及科学计数法（如 1e-3）；非法或负数返回 undefined */
export function parseCpuMilli(raw?: string): number | undefined {
  if (!raw) return undefined
  const t = raw.trim()
  if (!t) return undefined
  if (/^(?:\d+(?:\.\d+)?|\.\d+)[eE][+-]?\d+$/.test(t)) {
    const cores = Number(t)
    return Number.isFinite(cores) && cores >= 0 ? Math.round(cores * 1000) : undefined
  }
  const m = /^(\d+(?:\.\d+)?|\.\d+)(n|u|m|k|K)?$/.exec(t)
  if (!m) return undefined
  const v = Number(m[1])
  if (!Number.isFinite(v) || v < 0) return undefined
  switch (m[2]) {
    case 'n':
      return Math.round(v / 1e6)
    case 'u':
      return Math.round(v / 1e3)
    case 'm':
      return Math.round(v)
    case 'k':
    case 'K':
      return Math.round(v * 1e6)
    default:
      return Math.round(v * 1000)
  }
}

const MEM_BIN_UNIT: Record<string, number> = {
  Ki: 1024,
  Mi: 1024 ** 2,
  Gi: 1024 ** 3,
  Ti: 1024 ** 4,
  Pi: 1024 ** 5,
  Ei: 1024 ** 6,
}

const MEM_DEC_UNIT: Record<string, number> = {
  k: 1e3,
  K: 1e3,
  M: 1e6,
  G: 1e9,
  T: 1e12,
  P: 1e15,
  E: 1e18,
}

/** K8s 内存数量解析：支持 Ki/Mi/Gi/Ti/Pi/Ei、k/K/M/G/T/P/E、科学计数法（如 129e6）及纯字节数；非法或负数返回 undefined */
export function parseMemBytes(raw?: string): number | undefined {
  if (!raw) return undefined
  const t = raw.trim()
  if (!t) return undefined
  if (/^(?:\d+(?:\.\d+)?|\.\d+)[eE][+-]?\d+$/.test(t)) {
    const val = Number(t)
    return Number.isFinite(val) && val >= 0 ? Math.round(val) : undefined
  }
  const m = /^(\d+(?:\.\d+)?|\.\d+)\s*(Ki|Mi|Gi|Ti|Pi|Ei|k|K|M|G|T|P|E)?$/.exec(t)
  if (!m) return undefined
  const val = Number(m[1])
  if (!Number.isFinite(val) || val < 0) return undefined
  const unit = m[2]
  if (!unit) return Math.round(val)
  if (unit in MEM_BIN_UNIT) return Math.round(val * MEM_BIN_UNIT[unit])
  if (unit in MEM_DEC_UNIT) return Math.round(val * MEM_DEC_UNIT[unit])
  return undefined
}

export interface ContainerResourceSpecLike {
  restartPolicy?: string
  resources?: {
    requests?: { cpu?: string; memory?: string }
    limits?: { cpu?: string; memory?: string }
  }
}

export interface PodResourceSpecLike {
  spec?: {
    initContainers?: ContainerResourceSpecLike[]
    containers?: ContainerResourceSpecLike[]
  }
}

/**
 * Pod 级稳态 requests/limits 汇总：主容器 + K8s 1.28+ 常驻原生 Sidecar (initContainers.restartPolicy === 'Always') 求和
 * （与 metrics.k8s.io Pod 级运行期指标口径对齐；一次性 Init 容器退出后不占稳态配额），全部常驻容器未设置则为 undefined
 */
export function podResources(p: PodResourceSpecLike): {
  reqCpu?: number
  limCpu?: number
  reqMem?: number
  limMem?: number
} {
  let reqCpu = 0
  let limCpu = 0
  let reqMem = 0
  let limMem = 0
  let hasReqCpu = false
  let hasLimCpu = false
  let hasReqMem = false
  let hasLimMem = false
  for (const c of podSteadyStateContainers(p.spec)) {
    const a = parseCpuMilli(c.resources?.requests?.cpu)
    if (a != null) {
      reqCpu += a
      hasReqCpu = true
    }
    const b = parseCpuMilli(c.resources?.limits?.cpu)
    if (b != null) {
      limCpu += b
      hasLimCpu = true
    }
    const d = parseMemBytes(c.resources?.requests?.memory)
    if (d != null) {
      reqMem += d
      hasReqMem = true
    }
    const e = parseMemBytes(c.resources?.limits?.memory)
    if (e != null) {
      limMem += e
      hasLimMem = true
    }
  }
  return {
    reqCpu: hasReqCpu ? reqCpu : undefined,
    limCpu: hasLimCpu ? limCpu : undefined,
    reqMem: hasReqMem ? reqMem : undefined,
    limMem: hasLimMem ? limMem : undefined,
  }
}

/** Pod 配额使用率% = 用量 ÷ 上限（未设上限时 ÷ 请求），分母缺失或 ≤0 返回 undefined */
export function pctOf(usage: number, req?: number, lim?: number): number | undefined {
  if (!Number.isFinite(usage) || usage < 0) return undefined
  const denom = lim ?? req
  return denom != null && Number.isFinite(denom) && denom > 0 ? Math.round((usage / denom) * 100) : undefined
}

/**
 * 计算 Pod 占主机物理容量百分比文本：
 * - 分母 ≤ 0、缺失或非有限数值返回 undefined
 * - used ≤ 0 返回 '0.0%'
 * - used > 0 但四舍五入到 1 位小数为 0（即 < 0.05%）返回 '<0.1%'，绝不把非零占用展示为 '0.0%'
 * - 其余保留 1 位小数（如 '3.2%'）
 */
export function fmtHostPct(used?: number, hostTotal?: number): string | undefined {
  if (
    used == null ||
    hostTotal == null ||
    !Number.isFinite(used) ||
    !Number.isFinite(hostTotal) ||
    hostTotal <= 0
  ) {
    return undefined
  }
  if (used <= 0) return '0.0%'
  const rawPct = (used / hostTotal) * 100
  const rounded = Math.round(rawPct * 10) / 10
  if (rounded === 0) return '<0.1%'
  return `${rounded.toFixed(1)}%`
}

export type MetricSortField = 'cpu' | 'memory'
export type MetricSortOrder = 'ascend' | 'descend'

export interface SortablePodLike {
  metadata?: {
    name?: string
    namespace?: string
    creationTimestamp?: string
  }
}

function podMetricKey(p: SortablePodLike): string {
  return `${p.metadata?.namespace ?? ''}/${p.metadata?.name ?? ''}`
}

function comparePodsCreationDesc(a: SortablePodLike, b: SortablePodLike): number {
  const ta = a.metadata?.creationTimestamp ? new Date(a.metadata.creationTimestamp).getTime() : 0
  const tb = b.metadata?.creationTimestamp ? new Date(b.metadata.creationTimestamp).getTime() : 0
  const safeTa = Number.isNaN(ta) ? 0 : ta
  const safeTb = Number.isNaN(tb) ? 0 : tb
  if (safeTa !== safeTb) return safeTb - safeTa
  const nsA = a.metadata?.namespace ?? ''
  const nsB = b.metadata?.namespace ?? ''
  if (nsA !== nsB) return nsA.localeCompare(nsB)
  return (a.metadata?.name ?? '').localeCompare(b.metadata?.name ?? '')
}

/**
 * 全站统一的 Pod 实时指标排序比较器（按绝对值 cpuUsageMilli / memUsageBytes）：
 * - 实时指标存在但为 0（如空闲 Running Pod 0m）参与正常数值比较（升序排最前、降序排有指标末尾）；
 * - 无实时指标的 Pod（如 Completed / Pending / 指标缺失）在升序与降序下均固定排在末尾；
 * - 数值相等或双双无指标时，按创建时间倒序 + namespace/name 字典序稳定兜底。
 */
export function comparePodMetric(
  a: SortablePodLike,
  b: SortablePodLike,
  metricByKey: ReadonlyMap<string, PodMetric>,
  field: MetricSortField,
  order: MetricSortOrder,
): number {
  const mA = metricByKey.get(podMetricKey(a))
  const mB = metricByKey.get(podMetricKey(b))
  const hasA = mA != null
  const hasB = mB != null
  if (hasA !== hasB) {
    return hasA ? -1 : 1
  }
  if (mA && mB) {
    const vA = field === 'cpu' ? mA.cpuUsageMilli : mA.memUsageBytes
    const vB = field === 'cpu' ? mB.cpuUsageMilli : mB.memUsageBytes
    if (vA !== vB) {
      return order === 'ascend' ? vA - vB : vB - vA
    }
  }
  return comparePodsCreationDesc(a, b)
}
