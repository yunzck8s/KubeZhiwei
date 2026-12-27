import type {
  ActiveAlert,
  AlertReportStatus,
  AlertReportSummary,
  Silence,
  SilenceMatcher,
} from '../../api/alerts'

export type AlertTab = 'active' | 'silence' | 'reports'
export type AlertViewMode = 'karma' | 'service' | 'flat'
export type KpiFilter = 'all' | 'firing' | 'critical' | 'warning' | 'info' | 'silenced' | 'inhibited'
export type RefreshInterval = 0 | 15000 | 30000
export type SilenceStatusFilter = 'all' | 'active' | 'pending' | 'expired'
export type MatcherOp = '=' | '!=' | '=~' | '!~'

export interface LabelChipFilter {
  name: string
  value: string
  equal: boolean
}

export interface MatcherRow {
  name: string
  op: MatcherOp
  value: string
}

export interface SeverityMeta {
  c: string
  tint: string
  tag: 'error' | 'warning' | 'processing' | 'default'
  label: string
  rank: number
}

export const SEV: Record<string, SeverityMeta> = {
  critical: {
    c: 'var(--cds-error)',
    tint: 'var(--cds-tint-error)',
    tag: 'error',
    label: '严重',
    rank: 0,
  },
  warning: {
    c: 'var(--cds-warning)',
    tint: 'var(--cds-tint-warning)',
    tag: 'warning',
    label: '警告',
    rank: 1,
  },
  info: {
    c: 'var(--cds-info)',
    tint: 'var(--cds-tint-cyan)',
    tag: 'processing',
    label: '提示',
    rank: 2,
  },
}

const UNKNOWN_SEV = (raw?: string): SeverityMeta => ({
  c: 'var(--cds-text-tertiary)',
  tint: 'var(--cds-alpha-1)',
  tag: 'default',
  label: raw || '未知',
  rank: 3,
})

export const sevOfSeverity = (severity?: string): SeverityMeta =>
  (severity ? SEV[severity] : undefined) ?? UNKNOWN_SEV(severity)

export const sevOf = (a: { labels: Record<string, string> }): SeverityMeta =>
  sevOfSeverity(a.labels.severity)

export const sevOfReport = (r: AlertReportSummary): SeverityMeta =>
  sevOfSeverity(r.severity || r.labels.severity)

export function cleanAnnotationText(text?: string): string {
  if (!text) return ''
  return text.replace(/<\/?font[^>]*>/gi, '').trim()
}

export function stripPodWorkload(pod?: string): string {
  if (!pod) return ''
  const depMatch = pod.match(/^(.+)-[a-f0-9]{6,10}-[a-z0-9]{5}$/)
  if (depMatch) return depMatch[1]
  const stsMatch = pod.match(/^(.+)-\d+$/)
  if (stsMatch) return stsMatch[1]
  return pod
}

export interface AlertEntity {
  service: string
  scope: string
  subTarget: string
  entityKey: string
}

const IGNORED_COLLECTOR_JOBS = new Set([
  'kube-state-metrics',
  'kubelet',
  'node-exporter',
  'cadvisor',
  'prometheus',
  'vmagent',
])

export function extractAlertEntity(
  labels: Record<string, string>,
  annotations?: Record<string, string>,
): AlertEntity {
  const workloadFromPod = stripPodWorkload(labels.pod)
  const rawJob = labels.job || ''
  const normalizedJob = rawJob.replace(/^[^/]+\//, '')
  const ignoreJob = !normalizedJob || IGNORED_COLLECTOR_JOBS.has(normalizedJob)
  const annotatedService = (annotations?.service || '').trim()

  const service =
    labels.service ||
    annotatedService ||
    labels.application ||
    labels.app ||
    labels['app.kubernetes.io/name'] ||
    labels.app_kubernetes_io_name ||
    labels.deployment ||
    labels.statefulset ||
    labels.daemonset ||
    workloadFromPod ||
    (labels.container && labels.container !== 'POD' ? labels.container : '') ||
    (!ignoreJob ? normalizedJob : '') ||
    labels.domain ||
    labels.node ||
    labels.instance ||
    labels.path ||
    labels.top_path ||
    labels.alert_type ||
    '未标记服务'

  const scope =
    labels.namespace ||
    (labels.entrance === 'external'
      ? '外网入口'
      : labels.entrance === 'internal'
        ? '内网入口'
        : '')

  const subParts: string[] = []
  if (labels.domain && labels.domain !== service) {
    subParts.push(labels.domain)
  } else if (labels.instance && labels.instance !== service && labels.instance !== labels.pod && labels.path) {
    subParts.push(labels.instance)
  }
  if (labels.path && labels.path !== service) {
    subParts.push(labels.path)
  } else if (labels.top_path && labels.top_path !== service) {
    subParts.push(labels.top_path)
  }
  if (labels.pod && labels.pod !== service) subParts.push(labels.pod)
  if (
    labels.instance &&
    labels.instance !== service &&
    labels.instance !== labels.pod &&
    labels.instance !== labels.domain &&
    !subParts.includes(labels.instance)
  ) {
    subParts.push(labels.instance)
  }

  const subTarget = subParts.join(' · ')
  const entityKey = scope ? `${scope}/${service}` : service
  return { service, scope, subTarget, entityKey }
}

export function targetOf(a: {
  labels: Record<string, string>
  annotations?: Record<string, string>
}): string {
  const ent = extractAlertEntity(a.labels, a.annotations)
  const prefix = ent.scope ? `[${ent.scope}] ${ent.service}` : ent.service
  return ent.subTarget ? `${prefix} · ${ent.subTarget}` : prefix
}

export function sinceCn(iso: string): string {
  const t = new Date(iso).getTime()
  if (Number.isNaN(t)) return '-'
  const s = Math.max(0, Math.floor((Date.now() - t) / 1000))
  const d = Math.floor(s / 86400)
  if (d > 0) return `${d}d ${Math.floor((s % 86400) / 3600)}h`
  const h = Math.floor(s / 3600)
  if (h > 0) return `${h}h ${Math.floor((s % 3600) / 60)}m`
  const m = Math.floor(s / 60)
  if (m > 0) return `${m}m`
  return `${s}s`
}

export function untilCn(iso: string): string {
  const t = new Date(iso).getTime()
  if (Number.isNaN(t)) return '-'
  const s = Math.floor((t - Date.now()) / 1000)
  if (s <= 0) return '已到期'
  const d = Math.floor(s / 86400)
  if (d > 0) return `${d}d ${Math.floor((s % 86400) / 3600)}h`
  const h = Math.floor(s / 3600)
  if (h > 0) return `${h}h ${Math.floor((s % 3600) / 60)}m`
  const m = Math.floor(s / 60)
  if (m > 0) return `${m}m`
  return `${s}s`
}

export function fmtTime(iso?: string): string {
  if (!iso) return '-'
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return '-'
  return t.toLocaleString('zh-CN', { hour12: false })
}

export function fmtShortTime(iso?: string): string {
  if (!iso) return '-'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '-'
  const p = (n: number) => (n < 10 ? `0${n}` : String(n))
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

export function fmtClock(ts: number): string {
  const d = new Date(ts)
  const p = (n: number) => (n < 10 ? `0${n}` : String(n))
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

export function durCn(from?: string, to?: string): string {
  if (!from || !to) return '-'
  const a = new Date(from).getTime()
  const b = new Date(to).getTime()
  if (Number.isNaN(a) || Number.isNaN(b)) return '-'
  const s = Math.max(0, Math.round((b - a) / 1000))
  if (s < 60) return `${s}s`
  return `${Math.floor(s / 60)}m ${s % 60}s`
}

export const OP_OPTIONS: MatcherOp[] = ['=', '!=', '=~', '!~']

export const matcherOp = (m: SilenceMatcher): MatcherOp =>
  m.is_regex ? (m.is_equal ? '=~' : '!~') : m.is_equal ? '=' : '!='

export const matcherStr = (m: SilenceMatcher): string => `${m.name}${matcherOp(m)}"${m.value}"`

export function toLocalDatetimeInput(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const p = (n: number) => (n < 10 ? `0${n}` : String(n))
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`
}

export const REPORT_STATUS_LABEL: Record<AlertReportStatus, string> = {
  running: '分析中',
  done: '已完成',
  failed: '失败',
}

export const reportKey = (fingerprint: string, startsAt: string): string =>
  `${fingerprint}|${new Date(startsAt).getTime()}`

const FENCE_OPEN_RE = /^\s*(`{3,}|~{3,})(.*)$/

/** 摘要隐藏历史 A2UI，保留其他围栏的内容、缩进及空行。 */
function stripLegacyA2UIFences(md: string): string {
  const kept: string[] = []
  let fence = ''
  let legacy = false
  let stripped = false
  let pendingBlank = false
  for (const line of md.split(/\r?\n/)) {
    if (fence) {
      if (!legacy) kept.push(line)
      const trimmed = line.trim()
      if (trimmed.startsWith(fence) && [...trimmed].every((ch) => ch === fence[0])) {
        fence = ''
      }
      continue
    }
    const open = FENCE_OPEN_RE.exec(line)
    if (open) {
      fence = open[1]
      legacy = /^a2ui(?:-json)?(?:\s|$)/i.test(open[2].trim())
      if (legacy) {
        stripped = true
        continue
      }
    }
    if (!line.trim()) {
      pendingBlank = true
      continue
    }
    if (pendingBlank && kept.length) kept.push('')
    pendingBlank = false
    kept.push(line)
  }
  return stripped ? kept.join('\n') : md
}

export function reportSummary(md: string): string {
  const t = stripLegacyA2UIFences(md).trim()
  const h = t.search(/\n##\s/)
  const s = h > 0 ? t.slice(0, h) : t
  return s.length > 300 ? `${s.slice(0, 300)}…` : s
}

export const COLLECTOR_NOISE_LABELS = new Set([
  'prometheus',
  'prometheus_replica',
  'vmagent_ha',
  'replica',
  'endpoint',
  '__name__',
  'alertgroup',
  'project',
  'job',
  'exported_job',
  'exported_instance',
  'exported_namespace',
])

export const SERVICE_VIEW_TITLE_LABELS = new Set([
  'service',
  'application',
  'app',
  'app.kubernetes.io/name',
  'app_kubernetes_io_name',
  'deployment',
  'statefulset',
  'daemonset',
  'namespace',
  'entrance',
])

export const INSTANCE_DETAIL_LABELS = new Set([
  'pod',
  'instance',
  'container',
  'container_name',
  'node',
  'path',
])

const BASE_NOISE_LABELS = new Set([
  'alertname',
  'severity',
  'domain',
  ...COLLECTOR_NOISE_LABELS,
  ...SERVICE_VIEW_TITLE_LABELS,
  ...INSTANCE_DETAIL_LABELS,
])

export function isNoiseOrCommonLabel(k: string, commonLabels: Record<string, string>): boolean {
  if (k in commonLabels) return true
  return BASE_NOISE_LABELS.has(k)
}

export function extractVisibleCommonLabels(
  commonLabels: Record<string, string>,
  viewMode: AlertViewMode,
): [string, string][] {
  return Object.entries(commonLabels).filter(([k]) => {
    if (COLLECTOR_NOISE_LABELS.has(k)) return false
    if (INSTANCE_DETAIL_LABELS.has(k)) return false
    if (viewMode === 'service' && SERVICE_VIEW_TITLE_LABELS.has(k)) return false
    return true
  })
}

export function extractUniqueRowLabels(
  labels: Record<string, string>,
  commonLabels: Record<string, string>,
): [string, string][] {
  return Object.entries(labels).filter(([k]) => !isNoiseOrCommonLabel(k, commonLabels))
}

export interface AlertPipelineCounts {
  total: number
  firing: number
  critical: number
  warning: number
  info: number
  silenced: number
  inhibited: number
  suppressed: number
}

/**
 * 告警状态计数单一事实来源：
 * - firing = critical + warning + info（未标注级别归入 info/提示桶，确保各分项之和严格等于 firing）
 * - total = firing + silenced + inhibited
 */
export function computeAlertCounts(items: ActiveAlert[]): AlertPipelineCounts {
  const c: AlertPipelineCounts = {
    total: items.length,
    firing: 0,
    critical: 0,
    warning: 0,
    info: 0,
    silenced: 0,
    inhibited: 0,
    suppressed: 0,
  }
  for (const a of items) {
    if (a.status === 'silenced') {
      c.silenced++
    } else if (a.status === 'inhibited') {
      c.inhibited++
    } else {
      c.firing++
      const sev = a.labels.severity
      if (sev === 'critical') c.critical++
      else if (sev === 'warning') c.warning++
      else c.info++
    }
  }
  c.suppressed = c.silenced + c.inhibited
  return c
}

export function matchesKpiFilter(a: ActiveAlert, filter: KpiFilter): boolean {
  switch (filter) {
    case 'all':
      return true
    case 'firing':
      return a.status === 'firing'
    case 'silenced':
      return a.status === 'silenced'
    case 'inhibited':
      return a.status === 'inhibited'
    case 'critical':
      return a.status === 'firing' && a.labels.severity === 'critical'
    case 'warning':
      return a.status === 'firing' && a.labels.severity === 'warning'
    case 'info':
      return a.status === 'firing' && a.labels.severity !== 'critical' && a.labels.severity !== 'warning'
  }
}

export interface AffectedServiceStat {
  entityKey: string
  service: string
  scope: string
  count: number
  firingCount: number
  worstRank: number
  worstColor: string
}

export function buildAffectedServices(items: ActiveAlert[]): AffectedServiceStat[] {
  const map = new Map<string, AffectedServiceStat>()
  for (const a of items) {
    const ent = extractAlertEntity(a.labels, a.annotations)
    const sev = sevOf(a)
    const isFiring = a.status === 'firing'
    const existing = map.get(ent.entityKey)
    if (!existing) {
      map.set(ent.entityKey, {
        entityKey: ent.entityKey,
        service: ent.service,
        scope: ent.scope,
        count: 1,
        firingCount: isFiring ? 1 : 0,
        worstRank: isFiring ? sev.rank : sev.rank + 10,
        worstColor: isFiring ? sev.c : 'var(--cds-text-muted)',
      })
    } else {
      existing.count++
      if (isFiring) existing.firingCount++
      const effectiveRank = isFiring ? sev.rank : sev.rank + 10
      if (effectiveRank < existing.worstRank) {
        existing.worstRank = effectiveRank
        existing.worstColor = isFiring ? sev.c : 'var(--cds-text-muted)'
      }
    }
  }
  return Array.from(map.values()).sort((a, b) => {
    if (a.worstRank !== b.worstRank) return a.worstRank - b.worstRank
    if (b.firingCount !== a.firingCount) return b.firingCount - a.firingCount
    return b.count - a.count
  })
}

export function filterActiveAlerts(
  items: ActiveAlert[],
  opts: {
    kpiFilter: KpiFilter
    serviceFilter: string
    labelFilters: LabelChipFilter[]
    searchQuery: string
  },
): ActiveAlert[] {
  const q = opts.searchQuery.trim().toLowerCase()
  return items.filter((a) => {
    if (!matchesKpiFilter(a, opts.kpiFilter)) return false
    const ent = extractAlertEntity(a.labels, a.annotations)
    if (opts.serviceFilter && ent.entityKey !== opts.serviceFilter) return false
    for (const lf of opts.labelFilters) {
      const val = a.labels[lf.name] ?? ''
      if (lf.equal && val !== lf.value) return false
      if (!lf.equal && val === lf.value) return false
    }
    if (q) {
      const hay = [
        a.labels.alertname,
        ent.service,
        ent.scope,
        ent.subTarget,
        a.annotations.summary,
        a.annotations.description,
        ...Object.entries(a.labels).map(([k, v]) => `${k}=${v}`),
      ]
        .filter(Boolean)
        .join(' ')
        .toLowerCase()
      if (!hay.includes(q)) return false
    }
    return true
  })
}

export interface AlertGroup {
  groupKey: string
  scopeLabel: string
  displayTitle: string
  alerts: ActiveAlert[]
  commonLabels: Record<string, string>
  commonSummary: string
  worstSev: SeverityMeta
  distinctServices: number
  firingInGroup: number
  oldestStartsAt: string
}

function pickOldestAlert(alerts: ActiveAlert[]): ActiveAlert | undefined {
  let oldest = alerts[0]
  if (!oldest) return undefined
  let oldestTs = new Date(oldest.starts_at).getTime()
  for (const item of alerts) {
    const ts = new Date(item.starts_at).getTime()
    if (
      !Number.isNaN(ts) &&
      (Number.isNaN(oldestTs) || ts < oldestTs || (ts === oldestTs && item.fingerprint < oldest.fingerprint))
    ) {
      oldestTs = ts
      oldest = item
    }
  }
  return oldest
}

export function buildAlertGroups(items: ActiveAlert[], viewMode: AlertViewMode): AlertGroup[] {
  const byKey = new Map<string, ActiveAlert[]>()
  for (const a of items) {
    const key =
      viewMode === 'service'
        ? extractAlertEntity(a.labels, a.annotations).entityKey
        : a.labels.alertname || '未命名告警'
    const list = byKey.get(key) ?? []
    list.push(a)
    byKey.set(key, list)
  }

  return Array.from(byKey.entries())
    .map(([groupKey, groupAlerts]) => {
      const sorted = groupAlerts.toSorted((x, y) => {
        const xFiring = x.status === 'firing' ? 0 : 1
        const yFiring = y.status === 'firing' ? 0 : 1
        if (xFiring !== yFiring) return xFiring - yFiring
        const rDiff = sevOf(x).rank - sevOf(y).rank
        if (rDiff !== 0) return rDiff
        return new Date(y.starts_at).getTime() - new Date(x.starts_at).getTime()
      })

      const firstLabels = sorted[0]?.labels ?? {}
      const commonLabels: Record<string, string> = {}
      if (sorted.length > 1) {
        for (const [k, v] of Object.entries(firstLabels)) {
          if (k === 'alertname' || k === 'severity') continue
          if (sorted.every((item) => item.labels[k] === v)) {
            commonLabels[k] = v
          }
        }
      }

      const firstSummary = cleanAnnotationText(sorted[0]?.annotations?.summary || sorted[0]?.annotations?.description)
      const commonSummary =
        sorted.length > 1 &&
        firstSummary &&
        sorted.every(
          (item) => cleanAnnotationText(item.annotations?.summary || item.annotations?.description) === firstSummary,
        )
          ? firstSummary
          : ''

      const worstAlert = sorted[0]
      const worstSev = sevOf(worstAlert)
      const distinctServices = new Set(
        sorted.map((item) => extractAlertEntity(item.labels, item.annotations).entityKey),
      ).size
      const firingInGroup = sorted.filter((item) => item.status === 'firing').length
      const oldestStartsAt = pickOldestAlert(sorted)?.starts_at ?? ''

      const firstEntity = extractAlertEntity(firstLabels, sorted[0]?.annotations)
      const scopeLabel = viewMode === 'service' ? firstEntity.scope : ''
      const displayTitle = viewMode === 'service' ? firstEntity.service : groupKey

      return {
        groupKey,
        scopeLabel,
        displayTitle,
        alerts: sorted,
        commonLabels,
        commonSummary,
        worstSev,
        distinctServices,
        firingInGroup,
        oldestStartsAt,
      }
    })
    .sort((a, b) => {
      const aHasFiring = a.firingInGroup > 0 ? 0 : 1
      const bHasFiring = b.firingInGroup > 0 ? 0 : 1
      if (aHasFiring !== bHasFiring) return aHasFiring - bHasFiring
      if (a.worstSev.rank !== b.worstSev.rank) return a.worstSev.rank - b.worstSev.rank
      if (b.firingInGroup !== a.firingInGroup) return b.firingInGroup - a.firingInGroup
      if (a.alerts.length !== b.alerts.length) return b.alerts.length - a.alerts.length
      if (a.groupKey < b.groupKey) return -1
      if (a.groupKey > b.groupKey) return 1
      return 0
    })
}

export function buildSilenceMatchersFromAlert(a: ActiveAlert): MatcherRow[] {
  const rows: MatcherRow[] = []
  const pushIf = (k: string, val?: string) => {
    const v = val ?? a.labels[k]
    if (v) rows.push({ name: k, op: '=', value: v })
  }
  pushIf('alertname')
  pushIf('namespace')
  if (a.labels.service) pushIf('service')
  else if (a.labels.application) pushIf('application')
  else if (a.labels.app) pushIf('app')
  else if (a.labels.deployment) pushIf('deployment')
  else if (a.labels.pod) pushIf('pod')
  if (a.labels.domain) pushIf('domain')
  else if (a.labels.instance) pushIf('instance')
  pushIf('path')
  return rows.length ? rows : [{ name: '', op: '=', value: '' }]
}

export function buildSilenceMatchersFromGroup(
  groupKey: string,
  commonLabels: Record<string, string>,
  sampleAlert: ActiveAlert,
  viewMode: AlertViewMode,
): MatcherRow[] {
  const rows: MatcherRow[] = []
  if (viewMode === 'service') {
    const ent = extractAlertEntity(sampleAlert.labels, sampleAlert.annotations)
    if (sampleAlert.labels.namespace) rows.push({ name: 'namespace', op: '=', value: sampleAlert.labels.namespace })
    let matchedServiceKey = false
    for (const k of [
      'service',
      'application',
      'app',
      'app.kubernetes.io/name',
      'deployment',
      'statefulset',
      'daemonset',
      'domain',
      'node',
      'instance',
      'container',
      'path',
      'top_path',
    ]) {
      if (sampleAlert.labels[k] === ent.service) {
        rows.push({ name: k, op: '=', value: ent.service })
        matchedServiceKey = true
        break
      }
    }
    const rawJob = sampleAlert.labels.job
    if (!matchedServiceKey && rawJob && rawJob.replace(/^[^/]+\//, '') === ent.service) {
      rows.push({ name: 'job', op: '=', value: rawJob })
      matchedServiceKey = true
    }
    if (!matchedServiceKey && sampleAlert.labels.pod && ent.service !== '未标记服务') {
      rows.push({ name: 'pod', op: '=~', value: `^${ent.service}-.*` })
      matchedServiceKey = true
    }
    // 接口级 SLA 告警的动态 service 在 annotations 中（labels 仅含 instance/path）：
    // 回退携带组内一致或单实例的 instance/path 标签，避免退化为宽泛全局静默或无效 alertname
    if (!matchedServiceKey) {
      const hasMultiple = Object.keys(commonLabels).length > 0
      const inst = hasMultiple ? commonLabels.instance : sampleAlert.labels.instance
      const pathVal = hasMultiple ? commonLabels.path : sampleAlert.labels.path
      if (inst) rows.push({ name: 'instance', op: '=', value: inst })
      if (pathVal) rows.push({ name: 'path', op: '=', value: pathVal })
      if (!inst && !pathVal && sampleAlert.labels.alertname) {
        rows.push({ name: 'alertname', op: '=', value: sampleAlert.labels.alertname })
      }
    }
  } else if (sampleAlert.labels.alertname) {
    rows.push({ name: 'alertname', op: '=', value: sampleAlert.labels.alertname })
  }
  for (const [k, v] of Object.entries(commonLabels)) {
    if (!v) continue
    if (COLLECTOR_NOISE_LABELS.has(k)) continue
    if (viewMode === 'service' && INSTANCE_DETAIL_LABELS.has(k)) continue
    if (!rows.some((r) => r.name === k)) {
      rows.push({ name: k, op: '=', value: v })
    }
  }
  return rows.length ? rows : [{ name: 'alertname', op: '=', value: groupKey }]
}

export function computeHeadlineFinding(
  items: ActiveAlert[],
  counts: AlertPipelineCounts,
  affectedServices: AffectedServiceStat[],
  silences: Silence[],
): string {
  const activeSilenceCount = silences.filter((s) => s.status === 'active').length
  if (counts.firing === 0) {
    if (counts.suppressed > 0) {
      return `当前无触发中告警，${counts.suppressed} 条告警已被静默或抑制规则拦截（${activeSilenceCount} 条静默生效中）。`
    }
    return activeSilenceCount > 0
      ? `全集群无触发中告警，当前有 ${activeSilenceCount} 条静默规则生效中。`
      : '全集群无触发中告警，告警管道运行平稳。'
  }

  const firingAlerts = items.filter((a) => a.status === 'firing')
  const oldest = pickOldestAlert(firingAlerts) ?? firingAlerts[0]
  const oldestEnt = extractAlertEntity(oldest.labels, oldest.annotations)
  const firingServiceCount = affectedServices.filter((s) => s.firingCount > 0).length
  const sevParts: string[] = []
  if (counts.critical > 0) sevParts.push(`严重 ${counts.critical}`)
  if (counts.warning > 0) sevParts.push(`警告 ${counts.warning}`)
  if (counts.info > 0) sevParts.push(`提示 ${counts.info}`)

  return `${counts.firing} 条告警触发中（${sevParts.join(' · ')}），波及 ${firingServiceCount} 个服务对象；最久已持续 ${sinceCn(oldest.starts_at)}（${oldestEnt.service}）。`
}
