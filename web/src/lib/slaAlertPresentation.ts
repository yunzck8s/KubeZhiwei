import type { MonitorSLASettings, SLARulePosture } from '../api/monitor.ts'

export function slaSettingsSaveFeedback(settings: Pick<MonitorSLASettings, 'persistence_warning'>): {
  type: 'success' | 'warning'
  content: string
} {
  const warning = settings.persistence_warning?.trim()
  return warning
    ? { type: 'warning', content: warning }
    : { type: 'success', content: 'SLA 告警与过滤配置已保存并实时热生效' }
}

function fmtCleanPct(ratio: number): string {
  return String(Number((ratio * 100).toFixed(2)))
}

export function slaRuleThresholdLabel(
  rule: Pick<SLARulePosture, 'category' | 'threshold' | 'threshold_p1'>,
): string {
  switch (rule.category) {
    case 'error_5xx': {
      const p2 = `>${fmtCleanPct(rule.threshold)}%`
      return rule.threshold_p1 != null && rule.threshold_p1 > rule.threshold
        ? `${p2} (P1 >${fmtCleanPct(rule.threshold_p1)}%)`
        : p2
    }
    case 'latency_p95': {
      const p2 = `+${Math.round(rule.threshold * 100)}%`
      return rule.threshold_p1 != null && rule.threshold_p1 > rule.threshold
        ? `${p2} (P1 +${Math.round(rule.threshold_p1 * 100)}%)`
        : p2
    }
    case 'slow_cancel':
      return `499 >${fmtCleanPct(rule.threshold)}%`
    case 'client_4xx':
      return `4xx >${fmtCleanPct(rule.threshold)}%`
    case 'cancellation':
      return '持续高取消 / 慢取消'
    default:
      return `>${(rule.threshold * 100).toFixed(rule.category === 'p95_fluctuation' ? 0 : 1)}%`
  }
}

export function slaRuleEmptyDetail(
  rule: Pick<SLARulePosture, 'category' | 'scope' | 'enabled'>,
): string {
  if (rule.enabled === false) return '规则已停用 · 可在告警配置中开启'
  switch (rule.category) {
    case 'error_5xx':
      return '5xx 服务端异常 · 滑动窗口评估 · P1/P2 联动 AI 分诊'
    case 'latency_p95':
      return 'P95 对比基线与昨日同窗 · 仅 P1/P2 联动 AI 分诊'
    case 'slow_cancel':
      return 'HTTP 499 慢请求取消 · 计数+占比+耗时门控 · P3 通知'
    case 'client_4xx':
      return '客户端 4xx 异常（默认忽略 404）· P3 通知'
    case 'cancellation':
      return 'HTTP 499 独立评估 · P3 通知'
    default:
      return rule.scope === 'service'
        ? '跨入口服务聚合 · 联动 24h 发布核查'
        : '按入口+路径评估 · P1/P2 联动 AI 分诊'
  }
}

export function appendSlaPathPattern(
  existing: string[],
  raw: string,
): { next: string[]; error?: string } {
  const trimmed = raw.trim()
  if (!trimmed) {
    return { next: existing }
  }
  if (/^\*+$/.test(trimmed)) {
    return {
      next: existing,
      error: `忽略路径规则 "${trimmed}" 不能仅包含通配符 *`,
    }
  }
  const lower = trimmed.toLowerCase()
  if (existing.some((item) => item.trim().toLowerCase() === lower)) {
    return { next: existing }
  }
  return { next: [...existing, trimmed] }
}
