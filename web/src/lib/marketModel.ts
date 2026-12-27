// 应用市场纯逻辑辅助模块：分片规划、版本更新徽标分类、deploy.json 默认参数解析、Diff 统计与 Helm 纳管匹配。
// 相对导入严格带 .ts 后缀，供 Node 原生测试运行器直接执行。
import type {
  AdoptableHelmRelease,
  ClusterRegistryView,
  MarketAppSummary,
  MarketBundleHooksSpec,
  MarketClusterEnvHints,
  MarketDeployHooksInput,
  MarketImageArtifact,
  MarketImageSyncRecord,
  MarketReleaseItem,
  MarketToolImageOption,
} from '../api/market.ts'

export const DEFAULT_CHUNK_SIZE = 16 * 1024 * 1024
export const CHUNK_THRESHOLD_BYTES = 50 * 1024 * 1024
export const DEFAULT_CHUNK_MAX_ATTEMPTS = 5

const RETRYABLE_CHUNK_STATUSES = new Set([408, 409, 429, 503])
const PERMANENT_ABORT_CHUNK_STATUSES = new Set([400, 404, 410, 413, 422])

function getHttpStatusFromError(err: unknown): number | undefined {
  if (!err || typeof err !== 'object' || !('status' in err)) return undefined
  const st = (err as { status?: unknown }).status
  return typeof st === 'number' && Number.isFinite(st) ? st : undefined
}

export function isAbortDomError(err: unknown): boolean {
  return Boolean(err && typeof err === 'object' && 'name' in err && (err as { name?: unknown }).name === 'AbortError')
}

export function isRetryableChunkUploadStatus(status?: number | null): boolean {
  if (status === undefined || status === null) return true
  if (RETRYABLE_CHUNK_STATUSES.has(status)) return true
  return status >= 500
}

export function shouldAbortUploadSessionStatus(status?: number | null): boolean {
  if (status === undefined || status === null) return false
  return PERMANENT_ABORT_CHUNK_STATUSES.has(status)
}

export function shouldCleanupChunkUploadOnError(err: unknown): boolean {
  if (isAbortDomError(err)) return true
  return shouldAbortUploadSessionStatus(getHttpStatusFromError(err))
}

export function computeChunkRetryDelayMs(attempt: number, randomFn: () => number = Math.random): number {
  const safeAttempt = Math.max(1, Math.floor(attempt))
  const base = Math.min(8000, 400 * 2 ** (safeAttempt - 1))
  const r = Math.max(0, Math.min(0.999999, randomFn()))
  return base + Math.floor(r * 250)
}

export async function retryChunkPartUpload(opts: {
  maxAttempts?: number
  signal?: AbortSignal
  uploadAttempt: (attempt: number) => Promise<void>
  sleep: (ms: number, signal?: AbortSignal) => Promise<void>
  computeDelayMs?: (attempt: number) => number
}): Promise<void> {
  const maxAttempts = Math.max(1, Math.floor(opts.maxAttempts ?? DEFAULT_CHUNK_MAX_ATTEMPTS))
  const computeDelay = opts.computeDelayMs ?? computeChunkRetryDelayMs
  let lastErr: unknown = null
  for (let attempt = 1; attempt <= maxAttempts; attempt++) {
    if (opts.signal?.aborted) throw new DOMException('上传已取消', 'AbortError')
    try {
      await opts.uploadAttempt(attempt)
      return
    } catch (err) {
      lastErr = err
      if (isAbortDomError(err)) throw err
      const status = getHttpStatusFromError(err)
      if (status !== undefined && !isRetryableChunkUploadStatus(status)) throw err
      if (attempt < maxAttempts) {
        await opts.sleep(computeDelay(attempt), opts.signal)
      }
    }
  }
  throw lastErr instanceof Error ? lastErr : new Error('分片上传失败')
}

export interface UploadChunkPlanItem {
  partNum: number
  start: number
  end: number
  size: number
}

export function shouldUseChunkedUpload(totalBytes: number, hasSingleArchive: boolean): boolean {
  return hasSingleArchive && totalBytes > CHUNK_THRESHOLD_BYTES
}

export function planUploadChunks(
  totalBytes: number,
  partSize = DEFAULT_CHUNK_SIZE,
): UploadChunkPlanItem[] {
  if (totalBytes <= 0) return []
  const safePartSize = Math.max(1, Math.floor(partSize))
  const totalParts = Math.ceil(totalBytes / safePartSize)
  const parts: UploadChunkPlanItem[] = []
  for (let i = 0; i < totalParts; i++) {
    const start = i * safePartSize
    const end = Math.min(totalBytes, start + safePartSize)
    parts.push({
      partNum: i + 1,
      start,
      end,
      size: end - start,
    })
  }
  return parts
}

export type MarketPackageFileKind = 'bundle_tar_gz' | 'chart_tgz' | 'image_tar' | 'unknown'

export function classifyPackageFileKind(filename: string): MarketPackageFileKind {
  const lower = filename.trim().toLowerCase()
  if (lower.endsWith('.tar.gz') || lower.endsWith('.tar.xz') || lower.endsWith('.txz')) return 'bundle_tar_gz'
  if (lower.endsWith('.tgz')) return 'chart_tgz'
  if (lower.endsWith('.tar')) return 'image_tar'
  return 'unknown'
}

export interface SemVerParts {
  major: number
  minor: number
  patch: number
  prerelease: string
}

export function parseSemVer(raw?: string | null): SemVerParts | null {
  if (!raw) return null
  const trimmed = raw.trim().replace(/^v/i, '')
  const m = /^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/.exec(trimmed)
  if (!m) return null
  return {
    major: Number(m[1]),
    minor: Number(m[2]),
    patch: Number(m[3]),
    prerelease: m[4] ?? '',
  }
}

export function compareSemVer(a?: string | null, b?: string | null): number {
  const pa = parseSemVer(a)
  const pb = parseSemVer(b)
  if (!pa || !pb) {
    return (a ?? '').localeCompare(b ?? '')
  }
  if (pa.major !== pb.major) return pa.major > pb.major ? 1 : -1
  if (pa.minor !== pb.minor) return pa.minor > pb.minor ? 1 : -1
  if (pa.patch !== pb.patch) return pa.patch > pb.patch ? 1 : -1
  if (pa.prerelease === pb.prerelease) return 0
  if (!pa.prerelease) return 1
  if (!pb.prerelease) return -1
  return pa.prerelease.localeCompare(pb.prerelease)
}

export type MarketUpdateBadgeKind = 'chart_update' | 'image_update' | 'up_to_date' | 'unmanaged'

export interface MarketUpdateBadge {
  kind: MarketUpdateBadgeKind
  label: string
  tagColor: 'blue' | 'orange' | 'success' | 'default'
}

export function classifyMarketUpdate(input: {
  managed: boolean
  currentChartVersion?: string
  currentAppVersion?: string
  latestChartVersion?: string
  latestAppVersion?: string
  hasChartUpdate?: boolean
  hasImageUpdate?: boolean
}): MarketUpdateBadge {
  if (!input.managed) {
    return { kind: 'unmanaged', label: '未纳管', tagColor: 'default' }
  }
  const chartNewer =
    input.hasChartUpdate === true ||
    Boolean(
      input.latestChartVersion &&
        input.currentChartVersion &&
        compareSemVer(input.latestChartVersion, input.currentChartVersion) > 0,
    )
  if (chartNewer) {
    return { kind: 'chart_update', label: '有新 Chart', tagColor: 'blue' }
  }
  const imageNewer =
    input.hasImageUpdate === true ||
    Boolean(
      input.latestAppVersion &&
        input.currentAppVersion &&
        input.latestAppVersion.trim() !== '' &&
        input.latestAppVersion.trim() !== input.currentAppVersion.trim(),
    )
  if (imageNewer) {
    return { kind: 'image_update', label: '有新镜像', tagColor: 'orange' }
  }
  return { kind: 'up_to_date', label: '已最新', tagColor: 'success' }
}

export interface DeployDefaultsHint {
  namespace?: string
  releaseName?: string
  targets: Array<{ namespace: string; deploymentName: string }>
}

/** 解析离线包 deploy.json / deploy_defaults，兼容 nginx-proxy 的 deploymentNames[] 格式 */
export function parseDeployDefaultsHint(
  deployDefaults?: Record<string, unknown> | null,
): DeployDefaultsHint {
  if (!deployDefaults || typeof deployDefaults !== 'object') {
    return { targets: [] }
  }
  const targets: Array<{ namespace: string; deploymentName: string }> = []
  const rawNames = deployDefaults.deploymentNames
  if (Array.isArray(rawNames)) {
    for (const item of rawNames) {
      if (!item || typeof item !== 'object') continue
      const rec = item as Record<string, unknown>
      const ns = typeof rec.namespace === 'string' ? rec.namespace.trim() : ''
      const dep = typeof rec.deploymentName === 'string' ? rec.deploymentName.trim() : ''
      if (ns || dep) {
        targets.push({ namespace: ns, deploymentName: dep })
      }
    }
  }
  const explicitNs =
    typeof deployDefaults.namespace === 'string' ? deployDefaults.namespace.trim() : ''
  const explicitRelease =
    typeof deployDefaults.release_name === 'string'
      ? deployDefaults.release_name.trim()
      : typeof deployDefaults.releaseName === 'string'
        ? deployDefaults.releaseName.trim()
        : ''

  return {
    namespace: explicitNs || targets[0]?.namespace || undefined,
    releaseName: explicitRelease || targets[0]?.deploymentName || undefined,
    targets,
  }
}

export interface DiffSummaryStats {
  additions: number
  deletions: number
  hasChanges: boolean
  summaryText: string
}

export function formatDiffSummary(diffText?: string | null): DiffSummaryStats {
  if (!diffText || !diffText.trim()) {
    return { additions: 0, deletions: 0, hasChanges: false, summaryText: '无差异' }
  }
  let additions = 0
  let deletions = 0
  for (const line of diffText.split(/\r?\n/)) {
    if (line.startsWith('+++') || line.startsWith('---') || line.startsWith('@@')) continue
    if (line.startsWith('+')) additions++
    else if (line.startsWith('-')) deletions++
  }
  const hasChanges = additions > 0 || deletions > 0
  return {
    additions,
    deletions,
    hasChanges,
    summaryText: hasChanges ? `+${additions} / -${deletions} 行` : '无差异',
  }
}

export interface HelmReleaseMarketMatch {
  managed?: MarketReleaseItem
  adoptable?: AdoptableHelmRelease
  suggestedAppId?: string
  badge: MarketUpdateBadge
}

export function matchHelmReleaseToMarket(
  release: {
    name: string
    namespace: string
    cluster?: string
    chart?: string
    chartVersion?: string
    appVersion?: string
  },
  managedItems: MarketReleaseItem[],
  adoptableItems: AdoptableHelmRelease[],
  catalogApps: MarketAppSummary[] = [],
): HelmReleaseMarketMatch {
  const targetCluster = (release.cluster ?? '').trim()
  const managed = managedItems.find(
    (m) =>
      m.release_name === release.name &&
      m.namespace === release.namespace &&
      (!targetCluster || !m.cluster || m.cluster === targetCluster),
  )
  if (managed) {
    return {
      managed,
      suggestedAppId: managed.app_id,
      badge: classifyMarketUpdate({
        managed: true,
        currentChartVersion: managed.chart_version || release.chartVersion,
        currentAppVersion: managed.app_version || release.appVersion,
        latestChartVersion: managed.latest_chart_version,
        latestAppVersion: managed.latest_app_version,
        hasChartUpdate: managed.has_chart_update,
        hasImageUpdate: managed.has_image_update,
      }),
    }
  }
  const adoptable = adoptableItems.find(
    (a) =>
      a.release_name === release.name &&
      a.namespace === release.namespace &&
      (!targetCluster || !a.cluster || a.cluster === targetCluster),
  )
  const chartBase = (release.chart ?? '').trim().toLowerCase()
  const relName = release.name.trim().toLowerCase()
  const matchedApp = catalogApps.find((app) => {
    const id = (app.app_id ?? app.id ?? '').toLowerCase()
    const slug = (app.slug ?? '').toLowerCase()
    const name = (app.name ?? '').toLowerCase()
    return (
      (Boolean(chartBase) && (id === chartBase || slug === chartBase || name === chartBase)) ||
      (Boolean(relName) && (id === relName || slug === relName))
    )
  })
  return {
    adoptable,
    suggestedAppId: adoptable?.suggested_app_id || matchedApp?.app_id || matchedApp?.id,
    badge: classifyMarketUpdate({ managed: false }),
  }
}

/** 按集群与 artifact_id 精确匹配镜像同步记录（指定集群未同步时返回 null，绝不跨集群/跨制品冒名复用）。 */
export function pickImageSyncRecord(
  image: Pick<MarketImageArtifact, 'id' | 'sync_records'>,
  cluster?: string,
): MarketImageSyncRecord | null {
  const records = (image.sync_records ?? []).filter(
    (s) => !s.artifact_id || !image.id || s.artifact_id === image.id,
  )
  const targetCluster = (cluster ?? '').trim()
  if (targetCluster) {
    return records.find((s) => s.cluster === targetCluster) ?? null
  }
  return (
    records.find((s) => s.status === 'synced') ??
    records.find((s) => s.status === 'failed') ??
    records[0] ??
    null
  )
}

/** 校验编辑中的镜像仓库配置是否仍可保留已存密码（修改推送端点/拉取地址/定向 IP/用户名任一项即强制失效）。 */
export function canKeepExistingRegistryPassword(
  baseline: Pick<ClusterRegistryView, 'has_password' | 'push_endpoint' | 'pull_registry' | 'resolve_ip' | 'username'> | null | undefined,
  draft: {
    push_endpoint: string
    pull_registry: string
    resolve_ip: string
    username: string
  },
): boolean {
  if (!baseline?.has_password) return false
  return (
    draft.push_endpoint.trim() === (baseline.push_endpoint ?? '').trim() &&
    draft.pull_registry.trim() === (baseline.pull_registry ?? '').trim() &&
    draft.resolve_ip.trim() === (baseline.resolve_ip ?? '').trim() &&
    draft.username.trim() === (baseline.username ?? '').trim()
  )
}

/** 校验定向解析 IP（空串允许，非空须为合法且非回环/未指定/链路本地的 IPv4 或 IPv6 字面量）。 */
export function validateRegistryResolveIP(raw: string): string | null {
  const ip = raw.trim()
  if (!ip) return null
  const ipv4Match = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(ip)
  if (ipv4Match) {
    const octets = ipv4Match.slice(1).map(Number)
    if (octets.some((n) => n < 0 || n > 255)) {
      return '定向解析 IP 格式无效（每段须在 0~255 之间）'
    }
    const [a, b] = octets
    if (a === 127 || a === 0 || (a === 169 && b === 254) || a >= 224) {
      return '定向解析 IP 不可指向回环、未指定、链路本地 (169.254.x.x) 或组播地址'
    }
    return null
  }
  if (ip.includes(':')) {
    const lower = ip.toLowerCase()
    if (!/^[0-9a-f:]+$/i.test(lower)) {
      return '定向解析 IPv6 格式无效'
    }
    if (lower === '::' || lower === '::1' || lower.startsWith('fe80:') || lower.startsWith('ff')) {
      return '定向解析 IPv6 不可指向回环、未指定、链路本地或组播地址'
    }
    return null
  }
  return '定向解析 IP 必须为合法的 IPv4 或 IPv6 地址'
}

/** 深链匹配市场 Release 时同时校验 cluster（当上下文指定时）、namespace 与 release_name。 */
export function findMatchedMarketRelease(
  releases: MarketReleaseItem[],
  query: { cluster?: string; namespace?: string; releaseName?: string },
): MarketReleaseItem | null {
  const rel = (query.releaseName ?? '').trim()
  if (!rel) return null
  const ns = (query.namespace ?? '').trim()
  const cl = (query.cluster ?? '').trim()
  return (
    releases.find(
      (r) =>
        r.release_name === rel &&
        (!ns || r.namespace === ns) &&
        (!cl || r.cluster === cl),
    ) ?? null
  )
}

export interface RuntimeTypeMeta {
  runtimeType: 'k8s' | 'binary' | 'tool_image'
  label: string
  tagColor: 'blue' | 'purple' | 'cyan'
}

export function getRuntimeTypeMeta(runtimeType?: string | null): RuntimeTypeMeta {
  const norm = (runtimeType ?? '').trim().toLowerCase()
  if (norm === 'binary') {
    return { runtimeType: 'binary', label: '宿主机二进制', tagColor: 'purple' }
  }
  if (norm === 'tool_image') {
    return { runtimeType: 'tool_image', label: '工具镜像', tagColor: 'cyan' }
  }
  return { runtimeType: 'k8s', label: '容器应用', tagColor: 'blue' }
}

const DEFAULT_VARIANT_LABELS: Record<string, string> = {
  single: '单机模式',
  cluster: '高可用集群',
  binary: '二进制描述符',
  tool: '工具镜像',
}

export function getVariantLabel(variant?: string | null, variantLabel?: string | null): string {
  const v = (variant ?? '').trim()
  const l = (variantLabel ?? '').trim()
  if (!v || v === 'default') {
    return l || '默认'
  }
  const resolvedLabel = l || DEFAULT_VARIANT_LABELS[v.toLowerCase()] || ''
  if (!resolvedLabel || resolvedLabel === v) return v
  if (resolvedLabel.startsWith(`${v} `)) return resolvedLabel
  return `${v} · ${resolvedLabel}`
}

const PACKAGE_FORMAT_LABELS: Record<string, string> = {
  helm: 'Helm Chart',
  multi_variant_helm: '多变体 Helm',
  manifest_synth: '原生 YAML 自动合成',
  native_manifest: '原生 YAML 自动合成',
  synthesized_helm: '原生 YAML 自动合成',
  stack: 'Stack 多组件套装',
  binary: '二进制描述符',
  tool_image: '工具镜像',
}

export function getPackageFormatLabel(packageFormat?: string | null): string {
  const raw = (packageFormat ?? '').trim()
  if (!raw) return 'Helm Chart'
  return PACKAGE_FORMAT_LABELS[raw.toLowerCase()] ?? raw
}

function stripYamlScalarQuotes(raw: string): string {
  const trimmed = raw.trim()
  if (
    (trimmed.startsWith('"') && trimmed.endsWith('"')) ||
    (trimmed.startsWith("'") && trimmed.endsWith("'"))
  ) {
    return trimmed.slice(1, -1).trim()
  }
  return trimmed
}

/** 扫描 values.yaml 中出现的非模板 storageClass / storageClassName 名称（按首次出现顺序去重）。 */
export function detectStorageClassesInYaml(yamlText: string): string[] {
  if (!yamlText) return []
  const seen = new Set<string>()
  const result: string[] = []
  const lineRe = /^\s*(?:storageClassName|storageClass)\s*:\s*([^#\r\n]+?)(?:\s+#.*)?$/
  for (const line of yamlText.split(/\r?\n/)) {
    const m = lineRe.exec(line)
    if (!m) continue
    const val = stripYamlScalarQuotes(m[1])
    if (!val || val === 'null' || val === '~' || val === '-' || val.includes('{{')) continue
    if (!seen.has(val)) {
      seen.add(val)
      result.push(val)
    }
  }
  return result
}

/** 将 values.yaml 中指定旧 StorageClass 值替换为目标集群 StorageClass（保留缩进、引号风格与行尾注释）。 */
export function replaceStorageClassInYaml(
  yamlText: string,
  fromClasses: string[],
  toClass: string,
): string {
  const target = toClass.trim()
  if (!yamlText || !target) return yamlText
  const fromSet = new Set(fromClasses.map((s) => s.trim()).filter(Boolean))
  if (fromSet.size === 0) return yamlText

  const lineRe = /^(\s*(?:storageClassName|storageClass)\s*:\s*)(['"]?)([^\s#'"]+)(['"]?)(\s*(?:#.*)?)$/
  const lines = yamlText.split(/\r?\n/)
  const nextLines = lines.map((line) => {
    const m = lineRe.exec(line)
    if (!m) return line
    const [, prefix, openQ, curVal, closeQ, suffix] = m
    if (!fromSet.has(curVal) || curVal === target) return line
    const quote = openQ && openQ === closeQ ? openQ : ''
    return `${prefix}${quote}${target}${quote}${suffix}`
  })
  return nextLines.join(yamlText.includes('\r\n') ? '\r\n' : '\n')
}

function normalizeRegistryHost(raw: string): string {
  return raw
    .trim()
    .replace(/^https?:\/\//i, '')
    .replace(/\/+$/, '')
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/** 单趟替换 values.yaml 中的源镜像仓库前缀为集群拉取仓库地址，避免部分匹配与重复替换。 */
export function replaceRegistryPrefixInYaml(
  yamlText: string,
  sourceRegistries: string[],
  targetPullRegistry: string,
): string {
  const target = normalizeRegistryHost(targetPullRegistry)
  if (!yamlText || !target) return yamlText

  const sources = Array.from(
    new Set(
      sourceRegistries
        .map(normalizeRegistryHost)
        .filter((s) => Boolean(s) && s !== target),
    ),
  ).toSorted((a, b) => b.length - a.length)

  if (sources.length === 0) return yamlText

  const pattern = new RegExp(
    `(^|[\\s"':=,/])(${sources.map(escapeRegExp).join('|')})(?=\\/|['"\\s#]|$)`,
    'gm',
  )
  return yamlText.replace(pattern, `$1${target}`)
}

export function normalizeToolImageOptions(
  toolImages?: Array<string | MarketToolImageOption>,
  hint?: string,
): Array<{ value: string; label: string }> {
  const seen = new Set<string>()
  const out: Array<{ value: string; label: string }> = []
  const add = (value: string, label?: string) => {
    const clean = value.trim()
    if (!clean || seen.has(clean)) return
    seen.add(clean)
    out.push({ value: clean, label: label?.trim() || clean })
  }
  for (const item of toolImages ?? []) {
    if (typeof item === 'string') {
      add(item)
      continue
    }
    const target = (item.target_image || item.ref || '').trim()
    const named =
      item.image_name && item.image_tag
        ? `${item.image_name}:${item.image_tag}`
        : (item.source_image || item.image_name || '').trim()
    const val = target || named
    if (!val) continue
    const label = item.label || (target && named && target !== named ? `${named} → ${target}` : val)
    add(val, label)
  }
  if (hint?.trim()) {
    add(hint, `${hint.trim()} (包内推荐)`)
  }
  return out
}

export function buildInitialHooksInput(
  spec?: MarketBundleHooksSpec | null,
  envHints?: MarketClusterEnvHints | null,
): MarketDeployHooksInput {
  const out: MarketDeployHooksInput = {}
  if (spec?.flyway?.enabled) {
    const toolOpts = normalizeToolImageOptions(envHints?.tool_images, spec.flyway.tool_image_hint)
    out.flyway = {
      enabled: true,
      db_host: '',
      db_port: 3306,
      db_name: spec.flyway.default_database || '',
      db_user: 'root',
      db_password: '',
      tool_image: toolOpts[0]?.value || spec.flyway.tool_image_hint || '',
    }
  }
  if (spec?.nacos?.enabled) {
    out.nacos = {
      enabled: true,
      servers: envHints?.detected_nacos_servers?.length ? [...envHints.detected_nacos_servers] : [],
      namespace: spec.nacos.default_namespace || 'public',
      group: spec.nacos.default_group || 'DEFAULT_GROUP',
      username: 'nacos',
      password: '',
      overwrite_policy: 'skip_existing',
      db_host: '',
      db_port: 3306,
      db_name: spec.flyway?.default_database || '',
      db_user: '',
      db_password: '',
    }
  }
  return out
}

export function normalizeHooksPayload(
  spec: MarketBundleHooksSpec | null | undefined,
  input: MarketDeployHooksInput,
): MarketDeployHooksInput | undefined {
  if (!spec) return undefined
  const out: MarketDeployHooksInput = {}
  if (spec.flyway?.enabled && input.flyway) {
    out.flyway = input.flyway
  }
  if (spec.nacos?.enabled && input.nacos) {
    const nacos = { ...input.nacos }
    if (out.flyway?.enabled && !nacos.db_host?.trim() && out.flyway.db_host.trim()) {
      nacos.db_host = out.flyway.db_host
      nacos.db_port = out.flyway.db_port
      nacos.db_name = out.flyway.db_name
      nacos.db_user = out.flyway.db_user
      nacos.db_password = out.flyway.db_password
    }
    out.nacos = nacos
  }
  return out.flyway || out.nacos ? out : undefined
}

export {
  MARKET_UPLOAD_RESUME_PREFIX,
  PARSE_STAGE_LABELS,
  REDACTED_SECRET_PLACEHOLDER,
  STACK_INSTANCE_STATUS_META,
  STACK_STEP_STATUS_META,
  buildInitialStackParams,
  clearUploadResumeRecord,
  evalStackConditionExpr,
  executeConcurrentQueue,
  extractUploadedPartNumbers,
  getConditionalValuesNotes,
  getMarketUploadResumeKey,
  getParseStageLabel,
  isParamVisible,
  isStackApp,
  isTerminalStackStatus,
  matchResumableUploadSession,
  normalizeStackInstanceView,
  pollMarketBundleUntilReady,
  readUploadResumeRecord,
  resolveStackDefaultValue,
  writeUploadResumeRecord,
} from './marketStackModel.ts'
export type { MarketUploadResumeRecord, ResumedUploadSessionPlan, StackStatusDotKind, StorageLike } from './marketStackModel.ts'
