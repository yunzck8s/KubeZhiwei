// 集群健康度派生：由 firing 告警 / 节点就绪 / Pod 状态 / 事件 / 资源水位综合推导。
// 纯函数，规则简单可解释，供总览页 Hero 徽标使用。

export type HealthLevel = 'good' | 'warn' | 'bad'

export interface HealthInput {
  /** firing 告警数（接口不可用时按 0 传入） */
  firingAlerts: number
  /** Ready condition 非 True 的节点数 */
  notReadyNodes: number
  /** Failed 阶段的 Pod 数 */
  failedPods: number
  /** 最近一批事件中 type=Warning 的数量 */
  warningEvents: number
  /** 集群平均 CPU / 内存水位（metrics 不可用时传 undefined） */
  cpuPct?: number
  memPct?: number
}

export interface ClusterHealth {
  level: HealthLevel
  label: string
  /** 触发当前等级的原因（中文，按严重度排序） */
  reasons: string[]
}

export function clusterHealth(i: HealthInput): ClusterHealth {
  const badReasons: string[] = []
  const warnReasons: string[] = []

  if (i.firingAlerts > 0) badReasons.push(`${i.firingAlerts} 条告警 firing`)
  if (i.notReadyNodes > 0) badReasons.push(`${i.notReadyNodes} 个节点未就绪`)

  if (i.failedPods > 0) warnReasons.push(`${i.failedPods} 个 Pod Failed`)
  if (i.warningEvents >= 5) warnReasons.push(`近期 ${i.warningEvents} 条 Warning 事件`)
  if (i.cpuPct != null && i.cpuPct >= 85) warnReasons.push(`CPU 水位 ${i.cpuPct}% 偏高`)
  if (i.memPct != null && i.memPct >= 85) warnReasons.push(`内存水位 ${i.memPct}% 偏高`)

  if (badReasons.length > 0) {
    return { level: 'bad', label: '异常', reasons: [...badReasons, ...warnReasons] }
  }
  if (warnReasons.length > 0) {
    return { level: 'warn', label: '注意', reasons: warnReasons }
  }
  return { level: 'good', label: '良好', reasons: [] }
}
