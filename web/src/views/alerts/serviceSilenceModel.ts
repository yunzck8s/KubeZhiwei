import type { ActiveAlert, ServiceSilenceScope } from '../../api/alerts'
import type { Deployment } from '../../api/types'
import type { MatcherRow } from './alertModel'

export const ALL_SERVICE_SILENCE_SCOPES: readonly ServiceSilenceScope[] = [
  'sla_interface',
  'sla_service',
  'app_metrics',
  'workload',
]

export const SERVICE_SILENCE_SCOPE_META: Record<
  ServiceSilenceScope,
  { label: string; shortLabel: string; description: string }
> = {
  sla_interface: {
    label: '网关接口 SLA',
    shortLabel: '接口 SLA',
    description: '匹配经网关归属到该应用的接口级 SLA 告警（需应用名）',
  },
  sla_service: {
    label: '网关服务 SLA',
    shortLabel: '服务 SLA',
    description: '匹配 service 和 instance 均等于应用名的服务级 SLA 告警（需应用名）',
  },
  app_metrics: {
    label: '应用与 JVM 指标',
    shortLabel: '应用指标',
    description: '匹配 application 标签等于应用名的业务与 JVM 指标告警（需应用名）',
  },
  workload: {
    label: 'K8s 工作负载与 Pod',
    shortLabel: 'K8s 工作负载',
    description: '匹配指定命名空间下的 Deployment 及其所属 Pod 告警（需命名空间与 Deployment）',
  },
}

export const SERVICE_SILENCE_PRESETS: readonly {
  key: 'all' | 'sla' | 'app_k8s'
  label: string
  scopes: readonly ServiceSilenceScope[]
}[] = [
  { key: 'all', label: '全部板块', scopes: ALL_SERVICE_SILENCE_SCOPES },
  { key: 'sla', label: '仅网关 SLA', scopes: ['sla_interface', 'sla_service'] },
  { key: 'app_k8s', label: '仅应用与 K8s', scopes: ['app_metrics', 'workload'] },
]

// `@service` 是旧格式：不带 scopes，只覆盖下面三项。按板块选择的规则写成 `@service_v2`。
const SERVICE_MATCHER = '@service'
const SERVICE_MATCHER_V2 = '@service_v2'
const LEGACY_SERVICE_SILENCE_SCOPES: readonly ServiceSilenceScope[] = ['sla_service', 'app_metrics', 'workload']

export function isServiceMatcherName(name: string): boolean {
  return name === SERVICE_MATCHER || name === SERVICE_MATCHER_V2
}

const VALID_SCOPE_SET = new Set<string>(ALL_SERVICE_SILENCE_SCOPES)

export function normalizeServiceScopes(scopes?: readonly ServiceSilenceScope[] | null): ServiceSilenceScope[] {
  if (scopes == null) return [...ALL_SERVICE_SILENCE_SCOPES]
  return ALL_SERVICE_SILENCE_SCOPES.filter((scope) => scopes.includes(scope))
}

export function serviceScopeNeeds(scopes?: readonly ServiceSilenceScope[] | null) {
  const effective = normalizeServiceScopes(scopes)
  return {
    needApp:
      effective.includes('sla_interface') ||
      effective.includes('sla_service') ||
      effective.includes('app_metrics'),
    needWorkload: effective.includes('workload'),
  }
}

/**
 * 换选目标时从用户选定的板块推导有效板块：只收窄到目标具备字段的板块，从不扩大。
 * 一项都不具备时保持原选择，等待手动补全关联字段。
 */
export function scopesForTarget(
  intent: readonly ServiceSilenceScope[] | undefined,
  target: { application: string; namespace: string; deployment: string },
): ServiceSilenceScope[] | undefined {
  const wanted = normalizeServiceScopes(intent)
  const hasApp = target.application.trim() !== ''
  const hasWorkload = target.namespace.trim() !== '' && target.deployment.trim() !== ''
  const supported = wanted.filter((scope) => (scope === 'workload' ? hasWorkload : hasApp))
  const effective = supported.length > 0 ? supported : wanted
  return effective.length === ALL_SERVICE_SILENCE_SCOPES.length ? undefined : effective
}

export function formatServiceScopesSummary(scopes?: readonly ServiceSilenceScope[] | null): string {
  const effective = normalizeServiceScopes(scopes)
  if (effective.length === 0) return '未选择板块'
  if (effective.length === ALL_SERVICE_SILENCE_SCOPES.length) return '全部板块'
  return effective.map((scope) => SERVICE_SILENCE_SCOPE_META[scope].shortLabel).join(' · ')
}

function parseScopesField(raw: unknown): { ok: true; scopes?: ServiceSilenceScope[] } | { ok: false } {
  if (raw === undefined || raw === null) return { ok: true }
  if (!Array.isArray(raw) || raw.length === 0) return { ok: false }
  const seen = new Set<ServiceSilenceScope>()
  for (const item of raw) {
    if (typeof item !== 'string' || !VALID_SCOPE_SET.has(item)) return { ok: false }
    const scope = item as ServiceSilenceScope
    if (seen.has(scope)) return { ok: false }
    seen.add(scope)
  }
  return { ok: true, scopes: ALL_SERVICE_SILENCE_SCOPES.filter((scope) => seen.has(scope)) }
}

export interface ServiceTarget {
  application: string
  namespace: string
  deployment: string
  scopes?: ServiceSilenceScope[]
}

/** legacy 表示旧格式 `@service`：cluster 逐字相等，空值只匹配无集群标签的告警。 */
export type ServiceSeed = ServiceTarget & { cluster: string; legacy?: boolean }

// 仅用来推荐候选。提交后告警管道使用用户确认的原始名称精确匹配。
const candidateKey = (name: string) => name.replaceAll('-', '')

function applicationOf(alert: ActiveAlert) {
  const { labels, annotations } = alert
  if (labels.application) return labels.application
  if (labels.service && labels.service === labels.instance) return labels.service
  if (labels.alert_type === 'nginx_performance' && labels.level === 'interface') {
    const annotated = annotations?.service?.trim()
    if (annotated) return annotated
  }
  return ''
}

function deploymentOf(labels: ActiveAlert['labels']) {
  return labels.deployment || /^(.+)-[a-z0-9]{8,10}-[a-z0-9]{5}$/.exec(labels.pod ?? '')?.[1] || ''
}

export function serviceSeed(alert: ActiveAlert, active: ActiveAlert[] = []): ServiceSeed | null {
  const { labels } = alert
  const { cluster = '', namespace = '' } = labels
  const deployment = deploymentOf(labels)
  let application = applicationOf(alert)
  if (!application && !deployment) return null
  if (!application) {
    const names = new Set<string>()
    for (const otherAlert of active) {
      const { labels: other } = otherAlert
      const name = applicationOf(otherAlert)
      if (!name || (other.cluster ?? '') !== cluster) continue
      if (other.namespace && other.namespace !== namespace) continue
      const owner = deploymentOf(other)
      if (owner ? owner === deployment : candidateKey(name) === candidateKey(deployment)) {
        names.add(name)
      }
    }
    if (names.size === 1) application = [...names][0]
  }
  return { cluster, application, namespace, deployment }
}

// 组内按告警状态和级别排序，首条不一定带有工作负载标签。
export function groupServiceSeed(alerts: ActiveAlert[], active: ActiveAlert[] = []): ServiceSeed | null {
  let source: ActiveAlert | undefined
  for (const alert of alerts) {
    const application = applicationOf(alert)
    const deployment = deploymentOf(alert.labels)
    if (application && deployment) return serviceSeed(alert)
    if (!source && (application || deployment)) source = alert
  }
  return source ? serviceSeed(source, active) : null
}

export function serviceCandidates(seed: ServiceSeed, items: Deployment[]): ServiceTarget[] {
  const targets: ServiceTarget[] = []
  for (const { metadata } of items) {
    const { name, namespace } = metadata ?? {}
    if (!name || !namespace || (seed.namespace && namespace !== seed.namespace)) continue
    if (seed.deployment ? name !== seed.deployment : candidateKey(name) !== candidateKey(seed.application)) continue
    targets.push({
      application: seed.application || name,
      namespace,
      deployment: name,
      ...(seed.scopes ? { scopes: seed.scopes } : {}),
    })
  }
  return targets
}

export async function resolveService(seed: ServiceSeed): Promise<ServiceTarget[]> {
  const { getClusters, getDeployments } = await import('../../api/k8s')
  // K8s.Normalize 会将未知集群回退到默认集群，不能用默认集群推荐其它集群的工作负载。
  const { cluster, namespace } = seed
  if (cluster && !(await getClusters()).includes(cluster)) return []
  const { items } = await getDeployments({ cluster, namespace }, '', 1, 0)
  return serviceCandidates(seed, items ?? [])
}

export function serviceMatchers(seed: ServiceSeed, target: ServiceTarget): MatcherRow[] {
  const effective = normalizeServiceScopes(target.scopes)
  if (effective.length === 0) return []
  const { needApp, needWorkload } = serviceScopeNeeds(effective)
  const application = target.application.trim()
  const namespace = target.namespace.trim()
  const deployment = target.deployment.trim()
  if (needApp && !application) return []
  if (needWorkload && (!namespace || !deployment)) return []
  const payload = { application, namespace, deployment, scopes: effective }
  return [
    { name: 'cluster', op: '=', value: seed.cluster },
    { name: SERVICE_MATCHER_V2, op: '=', value: JSON.stringify(payload) },
  ]
}

export function parseServiceMatchers(rows: MatcherRow[]): ServiceSeed | null {
  const cluster = rows.find(row => row.name === 'cluster' && row.op === '=')
  const service = rows.find(row => isServiceMatcherName(row.name) && row.op === '=')
  if (rows.length !== 2 || !cluster || !service) return null
  try {
    const parsed = JSON.parse(service.value) as Record<string, unknown>
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null
    const scopeResult = parseScopesField(parsed.scopes)
    if (!scopeResult.ok) return null
    const legacy = service.name === SERVICE_MATCHER
    // 旧格式不带 scopes，新格式必须带。
    if (legacy !== (scopeResult.scopes === undefined)) return null
    const scopes = scopeResult.scopes ?? [...LEGACY_SERVICE_SILENCE_SCOPES]
    const { needApp, needWorkload } = serviceScopeNeeds(scopes)
    const rawApp = parsed.application === undefined ? '' : parsed.application
    const rawNs = parsed.namespace === undefined ? '' : parsed.namespace
    const rawDep = parsed.deployment === undefined ? '' : parsed.deployment
    if (typeof rawApp !== 'string' || typeof rawNs !== 'string' || typeof rawDep !== 'string') return null
    if (needApp && !rawApp.trim()) return null
    if (needWorkload && (!rawNs.trim() || !rawDep.trim())) return null
    return {
      cluster: cluster.value,
      application: rawApp,
      namespace: rawNs,
      deployment: rawDep,
      scopes,
      ...(legacy ? { legacy } : {}),
    }
  } catch {
    return null
  }
}
