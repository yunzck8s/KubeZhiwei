// 节点派生工具：角色 / 状态 / 标签与污点分类校验 / NoExecute 驱逐影响推导（供节点列表与节点详情共用）
import type { NodeDetail, Pod, Taint } from '../api/types'

const ROLE_PREFIX = 'node-role.kubernetes.io/'

/** 从节点 labels 推导角色（control-plane / master / worker …） */
export function nodeRoles(n: NodeDetail): string {
  const roles: string[] = []
  for (const k of Object.keys(n.metadata?.labels ?? {})) {
    if (k.startsWith(ROLE_PREFIX)) {
      const r = k.slice(ROLE_PREFIX.length)
      if (r) roles.push(r)
    }
  }
  if (roles.length === 0) return 'worker'
  return roles.join(', ')
}

export type NodeStatus = { label: string; tone: 'ready' | 'isolated' | 'notready' }

/** 推导节点状态：已隔离（cordon/污点）/ Ready / NotReady */
export function nodeStatus(n: NodeDetail): NodeStatus {
  const ready = (n.status?.conditions ?? []).find((c) => c.type === 'Ready')?.status === 'True'
  const tainted = (n.spec?.taints ?? []).length > 0
  if (n.spec?.unschedulable || tainted) return { label: '已隔离', tone: 'isolated' }
  if (ready) return { label: 'Ready', tone: 'ready' }
  return { label: 'NotReady', tone: 'notready' }
}

const K8S_NAME_RE = /^[a-z0-9A-Z]([a-z0-9A-Z._-]*[a-z0-9A-Z])?$/
const K8S_DNS_SUBDOMAIN_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/
const VALID_TAINT_EFFECTS: Record<string, true> = { NoSchedule: true, PreferNoSchedule: true, NoExecute: true }

/** 判断标签 key 是否为角色标签（允许用户在标签管理中增删改） */
export function isRoleLabelKey(key: string): boolean {
  const k = key.trim()
  return k === 'kubernetes.io/role' || k.startsWith(ROLE_PREFIX)
}

/** 判断标签 key 是否为受保护的系统只读标签（与后端 IsProtectedSystemLabelKey 规则严格一致） */
export function isSystemReadonlyLabelKey(key: string): boolean {
  const k = key.trim()
  if (isRoleLabelKey(k)) return false
  const slashIdx = k.indexOf('/')
  if (slashIdx <= 0) return false
  const domain = k.slice(0, slashIdx)
  return (
    domain === 'kubernetes.io' ||
    domain.endsWith('.kubernetes.io') ||
    domain === 'k8s.io' ||
    domain.endsWith('.k8s.io')
  )
}

/** 将节点 labels 切分为可编辑项（含角色与自定义）、系统只读项、纯自定义业务标签 */
export function splitNodeLabels(labels?: Record<string, string>): {
  editable: { k: string; v: string }[]
  system: { k: string; v: string }[]
  custom: { k: string; v: string }[]
} {
  const editable: { k: string; v: string }[] = []
  const system: { k: string; v: string }[] = []
  const custom: { k: string; v: string }[] = []
  for (const [k, v] of Object.entries(labels ?? {})) {
    if (isSystemReadonlyLabelKey(k)) {
      system.push({ k, v })
    } else {
      editable.push({ k, v })
      if (!isRoleLabelKey(k)) {
        custom.push({ k, v })
      }
    }
  }
  return { editable, system, custom }
}

/** 判断污点 key 是否为系统或退役受保护污点（只读，不可在常规污点编辑中增删改） */
export function isProtectedTaintKey(key: string): boolean {
  const k = key.trim()
  return (
    k === 'kubea.io/retired' ||
    k === 'node.kubernetes.io' ||
    k.startsWith('node.kubernetes.io/') ||
    k.startsWith('node.cloudprovider.kubernetes.io/')
  )
}

/** 将节点 taints 切分为可编辑污点与受保护只读污点 */
export function splitNodeTaints(taints?: Taint[]): {
  editable: { key: string; value: string; effect: string }[]
  protectedTaints: { key: string; value: string; effect: string }[]
} {
  const editable: { key: string; value: string; effect: string }[] = []
  const protectedTaints: { key: string; value: string; effect: string }[] = []
  for (const t of taints ?? []) {
    const item = {
      key: t.key ?? '',
      value: t.value ?? '',
      effect: t.effect ?? 'NoSchedule',
    }
    if (isProtectedTaintKey(item.key)) {
      protectedTaints.push(item)
    } else {
      editable.push(item)
    }
  }
  return { editable, protectedTaints }
}

function validateQualifiedNameFormat(raw: string, fieldLabel: string): string | null {
  const k = raw.trim()
  if (!k) return `${fieldLabel}不能为空`
  const parts = k.split('/')
  if (parts.length > 2) return `${fieldLabel}最多只能包含一个 "/"`
  const namePart = parts.length === 2 ? parts[1] : parts[0]
  const prefixPart = parts.length === 2 ? parts[0] : ''
  if (parts.length === 2) {
    if (!prefixPart) return `${fieldLabel}前缀不能为空`
    if (prefixPart.length > 253) return `${fieldLabel}前缀不能超过 253 个字符`
    if (!K8S_DNS_SUBDOMAIN_RE.test(prefixPart)) {
      return `${fieldLabel}前缀需为合法小写 DNS 子域名（仅含小写字母、数字、- 和 .）`
    }
  }
  if (!namePart) return `${fieldLabel}名称段不能为空`
  if (namePart.length > 63) return `${fieldLabel}名称段不能超过 63 个字符`
  if (!K8S_NAME_RE.test(namePart)) {
    return `${fieldLabel}名称段仅允许字母、数字及 -_. 且需以字母或数字开头结尾`
  }
  return null
}

/** 校验用户可编辑的节点标签 key */
export function validateLabelKey(key: string): string | null {
  const k = key.trim()
  if (!k) return '标签键不能为空'
  if (isSystemReadonlyLabelKey(k)) {
    return '系统保留前缀（kubernetes.io/*、k8s.io/*）为只读；如需设置角色请用 node-role.kubernetes.io/<角色>'
  }
  return validateQualifiedNameFormat(k, '标签键')
}

/** 校验节点标签或污点 value（允许空串） */
export function validateLabelValue(val: string): string | null {
  const v = val.trim()
  if (!v) return null
  if (v.length > 63) return '值长度不能超过 63 个字符'
  if (!K8S_NAME_RE.test(v)) {
    return '值仅允许字母、数字及 -_. 且需以字母或数字开头结尾'
  }
  return null
}

/** 校验单个污点 key */
export function validateTaintKey(key: string): string | null {
  const k = key.trim()
  if (!k) return '污点键不能为空'
  if (isProtectedTaintKey(k)) {
    return k === 'kubea.io/retired'
      ? '退役污点 kubea.io/retired 请通过「节点退役」流程管理'
      : '系统保留污点（node.kubernetes.io/*）为只读，禁止手动添加或修改'
  }
  return validateQualifiedNameFormat(k, '污点键')
}

/** 校验整组可编辑标签行，返回首条错误文案或 null */
export function validateLabelRows(rows: { k: string; v: string }[]): string | null {
  const seen = new Set<string>()
  for (const r of rows) {
    const k = r.k.trim()
    const v = r.v.trim()
    if (!k && !v) continue
    const keyErr = validateLabelKey(k)
    if (keyErr) return keyErr
    const valErr = validateLabelValue(v)
    if (valErr) return `标签 "${k}"：${valErr}`
    if (seen.has(k)) return `存在重复的标签键 "${k}"`
    seen.add(k)
  }
  return null
}

/** 校验整组可编辑污点行，返回首条错误文案或 null */
export function validateTaintRows(rows: { key: string; value: string; effect: string }[]): string | null {
  const seen = new Set<string>()
  for (const r of rows) {
    const k = r.key.trim()
    const v = r.value.trim()
    const effect = r.effect.trim()
    if (!k && !v) continue
    const keyErr = validateTaintKey(k)
    if (keyErr) return keyErr
    const valErr = validateLabelValue(v)
    if (valErr) return `污点 "${k}"：${valErr}`
    if (!VALID_TAINT_EFFECTS[effect]) {
      return `污点 "${k}" 的效果 "${effect}" 不合法`
    }
    const uniq = `${k}:${effect}`
    if (seen.has(uniq)) return `存在重复的污点键与效果组合 "${uniq}"`
    seen.add(uniq)
  }
  return null
}

/** 判断单个 Pod 是否容忍指定污点（DaemonSet 与静态镜像 Pod 默认免驱逐） */
export function podToleratesTaint(pod: Pod, taint: { key: string; value: string; effect: string }): boolean {
  if (pod.metadata?.ownerReferences?.some((o) => o.kind === 'DaemonSet')) {
    return true
  }
  if (pod.metadata?.annotations?.['kubernetes.io/config.mirror'] != null) {
    return true
  }
  for (const tol of pod.spec?.tolerations ?? []) {
    if (tol.effect && tol.effect !== taint.effect) {
      continue
    }
    if (tol.operator === 'Exists' && !tol.key) {
      return true
    }
    if (tol.key === taint.key && (tol.operator === 'Exists' || (tol.value ?? '') === (taint.value ?? ''))) {
      return true
    }
  }
  return false
}

/** 计算本次新增/变更的 NoExecute 污点及其将立即驱逐的节点业务 Pod 列表 */
export function previewNoExecuteEvictions(
  nodePods: Pod[],
  prevTaints: Taint[] | undefined,
  nextTaints: { key: string; value: string; effect: string }[],
): {
  addedNoExecute: { key: string; value: string; effect: string }[]
  affectedPods: Pod[]
} {
  const prevSet = new Set(
    (prevTaints ?? [])
      .filter((t) => t.key && t.effect === 'NoExecute')
      .map((t) => `${t.key ?? ''}=${t.value ?? ''}:${t.effect ?? ''}`),
  )
  const addedNoExecute = nextTaints
    .map((t) => ({ key: t.key.trim(), value: t.value.trim(), effect: t.effect.trim() }))
    .filter((t) => t.key && t.effect === 'NoExecute' && !prevSet.has(`${t.key}=${t.value}:${t.effect}`))

  if (addedNoExecute.length === 0) {
    return { addedNoExecute: [], affectedPods: [] }
  }

  const affectedPods = nodePods.filter((pod) =>
    addedNoExecute.some((taint) => !podToleratesTaint(pod, taint)),
  )
  return { addedNoExecute, affectedPods }
}

export const LABEL_PRESETS: { label: string; k: string; v: string }[] = [
  { label: '角色: worker', k: 'node-role.kubernetes.io/worker', v: '' },
  { label: '角色: ingress', k: 'node-role.kubernetes.io/ingress', v: '' },
  { label: '角色: storage', k: 'node-role.kubernetes.io/storage', v: '' },
  { label: '环境: prod', k: 'env', v: 'prod' },
  { label: '工作负载类型', k: 'workload-type', v: 'general' },
]

export const TAINT_PRESETS: { label: string; key: string; value: string; effect: string }[] = [
  { label: '专用节点 (NoSchedule)', key: 'dedicated', value: 'special', effect: 'NoSchedule' },
  { label: '尽量不调度 (PreferNoSchedule)', key: 'dedicated', value: 'special', effect: 'PreferNoSchedule' },
  { label: 'GPU 独占 (NoSchedule)', key: 'nvidia.com/gpu', value: 'present', effect: 'NoSchedule' },
  { label: '维护驱逐 (NoExecute)', key: 'maintenance', value: 'true', effect: 'NoExecute' },
]
