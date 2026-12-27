export type OverviewModuleId = 'capacity' | 'workloads' | 'activity' | 'sla' | 'ai' | 'ops'

export const DEFAULT_BENTO_ORDER: readonly OverviewModuleId[] = [
  'capacity',
  'workloads',
  'activity',
  'sla',
  'ai',
  'ops',
] as const

export const BENTO_MODULE_LABELS: Record<OverviewModuleId, string> = {
  capacity: '资源水位与容量矩阵',
  workloads: 'Pod / 命名空间 / 工作负载',
  activity: '节点负载与实时动态',
  sla: '业务 SLA 监控',
  ai: 'AI 告警分诊',
  ops: '运维作业与保障',
}

export const OVERVIEW_BENTO_STORAGE_KEY = 'kubea_overview_bento_order_v1'

export function readStoredBentoOrder(): OverviewModuleId[] {
  try {
    const raw = localStorage.getItem(OVERVIEW_BENTO_STORAGE_KEY)
    if (!raw) return [...DEFAULT_BENTO_ORDER]
    const parsed = JSON.parse(raw) as unknown
    if (!Array.isArray(parsed)) return [...DEFAULT_BENTO_ORDER]
    const validSet = new Set<string>(DEFAULT_BENTO_ORDER)
    const filtered = parsed.filter((x): x is OverviewModuleId => typeof x === 'string' && validSet.has(x))
    const unique = Array.from(new Set(filtered))
    // Append any newly added modules absent from older stored layouts
    for (const id of DEFAULT_BENTO_ORDER) {
      if (!unique.includes(id)) unique.push(id)
    }
    return unique
  } catch {
    return [...DEFAULT_BENTO_ORDER]
  }
}

export function saveBentoOrder(order: readonly OverviewModuleId[]): void {
  try {
    localStorage.setItem(OVERVIEW_BENTO_STORAGE_KEY, JSON.stringify(order))
  } catch {
    /* ignore */
  }
}
