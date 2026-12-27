export const ALL_DOMAINS_KEY = '__ALL__'
export const EMPTY_DOMAIN_KEY = '__EMPTY__'

/**
 * 将单接口记录的 domain 转为精确查询参数：
 * 当记录本身来自宿主机 Nginx / 历史日志的空 domain ('') 时，映射为 EMPTY_DOMAIN_KEY ('__EMPTY__')，
 * 避免与「跨全部入口汇总」(domain === '') 混淆导致单接口抽屉串入其他域名流量。
 */
export function toExactMonitorDomain(domain?: string): string {
  const trimmed = (domain ?? '').trim()
  return trimmed || EMPTY_DOMAIN_KEY
}

export type SlaDimension = 'service' | 'interface'

export interface ParsedSlaRouteState {
  slaDimension: SlaDimension
  selectedDomain: string
  rawDomain: string
  isAllDomains: boolean
  path: string
  targetService: string
  tableSearch: string
}

/**
 * 判断告警是否属于「服务级别」SLA 告警。
 * 服务级告警无 path / domain 标签，且 labels.instance 与 labels.service 均为微服务名，
 * 绝不能把 labels.instance 当作 Nginx 域名拼入 ?domain=。
 */
export function isServiceSlaAlert(
  labels: Record<string, string>,
  annotations?: Record<string, string>,
): boolean {
  const path = (labels.path || labels.top_path || '').trim()
  if (labels.level === 'service') return true
  if (labels.level === 'interface') return false
  if (path) return false
  if (
    labels.alert_type === 'nginx_performance' &&
    !(labels.domain || '').trim() &&
    Boolean((labels.service || annotations?.service || '').trim())
  ) {
    return true
  }
  return false
}

/**
 * 判断当前告警是否展示「跳转 SLA」快捷入口。
 */
export function canJumpToSla(
  labels: Record<string, string>,
  annotations?: Record<string, string>,
): boolean {
  return Boolean(
    (labels.domain || '').trim() ||
      (labels.path || '').trim() ||
      (labels.top_path || '').trim() ||
      labels.alert_type === 'nginx_performance' ||
      labels.alert_type === 'traffic' ||
      (labels.entrance || '').trim() ||
      labels.alertname?.startsWith('Nginx') ||
      isServiceSlaAlert(labels, annotations),
  )
}

/**
 * 根据告警 Labels / Annotations 构造跳转 /sla 的查询参数串（不含前导 ?）。
 * - 服务级告警：?scope=service&service=<svcName>[&domain=<explicitDomain>]
 * - 接口级/流量告警：?[domain=<dom>&]scope=interface&path=<path>（空 domain 时自动省略 domain 参数以落入全部入口汇总）
 */
export function buildSlaJumpSearch(
  labels: Record<string, string>,
  annotations?: Record<string, string>,
): string {
  const params = new URLSearchParams()

  if (isServiceSlaAlert(labels, annotations)) {
    params.set('scope', 'service')
    const svc = (labels.service || annotations?.service || labels.instance || '').trim()
    if (svc) {
      params.set('service', svc)
    }
    const explicitDomain = (labels.domain || '').trim()
    if (explicitDomain) {
      params.set('domain', explicitDomain)
    }
    return params.toString()
  }

  const dom = (labels.domain || labels.instance || '').trim()
  if (dom) {
    params.set('domain', dom)
  }
  const path = (labels.path || labels.top_path || '').trim()
  if (path) {
    params.set('scope', 'interface')
    params.set('path', path)
  } else if (labels.level === 'interface') {
    params.set('scope', 'interface')
  }
  return params.toString()
}

/**
 * 解析 /sla 页面 URL 查询参数。
 * 未指定 ?domain= 时默认选中 ALL_DOMAINS_KEY（跨入口汇总，传给后端 domain=''），
 * 消除 getMonitorDomains() 返回空数组时的初始化死锁与首屏瀑布等待。
 */
export function parseSlaSearchParams(searchParams: URLSearchParams): ParsedSlaRouteState {
  const rawScope = searchParams.get('scope')?.trim()
  const dom = searchParams.get('domain')?.trim() ?? ''
  const path = searchParams.get('path')?.trim() ?? ''
  const targetService = searchParams.get('service')?.trim() ?? ''

  const slaDimension: SlaDimension =
    rawScope === 'interface'
      ? 'interface'
      : rawScope === 'service'
        ? 'service'
        : path
          ? 'interface'
          : 'service'

  const selectedDomain = dom || ALL_DOMAINS_KEY
  const isAllDomains = selectedDomain === ALL_DOMAINS_KEY
  const rawDomain = isAllDomains ? '' : selectedDomain
  const tableSearch = slaDimension === 'service' ? targetService : path

  return {
    slaDimension,
    selectedDomain,
    rawDomain,
    isAllDomains,
    path,
    targetService,
    tableSearch,
  }
}
