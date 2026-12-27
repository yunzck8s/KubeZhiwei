// 应用市场多组件 Stack 编排与分片断点续传/异步轮询纯逻辑辅助模块。
// 相对导入严格带 .ts 后缀，供 Node 原生测试运行器直接执行。
import type {
  MarketAppSummary,
  MarketChartVersion,
  MarketClusterEnvHints,
  MarketUploadResult,
  MarketUploadSessionResp,
} from '../api/market.ts'
import type {
  MarketStackInstanceView,
  MarketStackParamSpec,
  MarketStackSpec,
} from '../api/marketStack.ts'

export const MARKET_UPLOAD_RESUME_PREFIX = 'kubea_market_upload:'

export interface MarketUploadResumeRecord {
  upload_id: string
  part_size: number
  total_parts: number
  expires_at?: string
}

export interface StorageLike {
  getItem: (key: string) => string | null
  setItem: (key: string, value: string) => void
  removeItem: (key: string) => void
}

export function getMarketUploadResumeKey(fileName: string, fileSize: number): string {
  return `${MARKET_UPLOAD_RESUME_PREFIX}${fileName}:${fileSize}`
}

export function readUploadResumeRecord(
  storage: StorageLike | null | undefined,
  fileName: string,
  fileSize: number,
): MarketUploadResumeRecord | null {
  if (!storage || !fileName || fileSize <= 0) return null
  try {
    const raw = storage.getItem(getMarketUploadResumeKey(fileName, fileSize))
    if (!raw) return null
    const parsed = JSON.parse(raw) as Partial<MarketUploadResumeRecord>
    if (!parsed || typeof parsed.upload_id !== 'string' || !parsed.upload_id.trim()) {
      return null
    }
    if (parsed.expires_at) {
      const exp = Date.parse(parsed.expires_at)
      if (Number.isFinite(exp) && exp <= Date.now()) {
        storage.removeItem(getMarketUploadResumeKey(fileName, fileSize))
        return null
      }
    }
    return {
      upload_id: parsed.upload_id,
      part_size: typeof parsed.part_size === 'number' ? parsed.part_size : 0,
      total_parts: typeof parsed.total_parts === 'number' ? parsed.total_parts : 0,
      expires_at: parsed.expires_at,
    }
  } catch {
    return null
  }
}

export function writeUploadResumeRecord(
  storage: StorageLike | null | undefined,
  fileName: string,
  fileSize: number,
  record: MarketUploadResumeRecord,
): void {
  if (!storage || !fileName || fileSize <= 0 || !record.upload_id) return
  try {
    storage.setItem(getMarketUploadResumeKey(fileName, fileSize), JSON.stringify(record))
  } catch {
    // 忽略浏览器隐私模式或配额异常
  }
}

export function clearUploadResumeRecord(
  storage: StorageLike | null | undefined,
  fileName: string,
  fileSize: number,
): void {
  if (!storage || !fileName) return
  try {
    storage.removeItem(getMarketUploadResumeKey(fileName, fileSize))
  } catch {
    // 忽略存储清理异常
  }
}

export function extractUploadedPartNumbers(
  uploadedParts?: Array<{ part_number?: number; part_num?: number } | number> | null,
): Set<number> {
  const set = new Set<number>()
  if (!Array.isArray(uploadedParts)) return set
  for (const item of uploadedParts) {
    if (typeof item === 'number' && Number.isInteger(item) && item >= 1) {
      set.add(item)
    } else if (item && typeof item === 'object') {
      const n = item.part_number ?? item.part_num
      if (typeof n === 'number' && Number.isInteger(n) && n >= 1) {
        set.add(n)
      }
    }
  }
  return set
}

export interface ResumedUploadSessionPlan {
  uploadId: string
  partSize: number
  totalParts: number
  uploadedParts: Set<number>
}

/** 校验 GET /api/market/packages/uploads/:uploadId 会话是否匹配当前文件并可断点续传（兼容后端 upload_id/file_size/part_size 与旧字段）。 */
export function matchResumableUploadSession(
  sess: Partial<MarketUploadSessionResp> | null | undefined,
  fileName: string,
  fileSize: number,
  fallbackPartSize: number,
  cachedPartSize = 0,
  cachedTotalParts = 0,
): ResumedUploadSessionPlan | null {
  if (!sess) return null
  const uploadId = (sess.upload_id || sess.id || '').trim()
  const sessFileSize = sess.file_size ?? sess.total_size
  const sessPartSize = sess.part_size ?? sess.chunk_size
  if (!uploadId || sess.status !== 'active' || sess.file_name !== fileName || sessFileSize !== fileSize) {
    return null
  }
  const partSize = sessPartSize || cachedPartSize || fallbackPartSize
  const totalParts = sess.total_parts || cachedTotalParts || Math.max(1, Math.ceil(fileSize / partSize))
  return {
    uploadId,
    partSize,
    totalParts,
    uploadedParts: extractUploadedPartNumbers(sess.uploaded_parts),
  }
}

export const PARSE_STAGE_LABELS: Record<string, string> = {
  verifying_extracting: '正在校验 SHA-256 并安全解包…',
  uploading_images: '正在去重归档离线镜像至对象存储…',
  parsing_charts: '正在解析 Chart / Stack 编排清单…',
  saving_metadata: '正在写入版本元数据…',
  assembling: '服务端正在合并分片…',
}

export function getParseStageLabel(stage?: string | null): string {
  const key = (stage ?? '').trim().toLowerCase()
  if (!key) return '正在后台异步解析离线包与镜像清单…'
  return PARSE_STAGE_LABELS[key] ?? `正在解析 (${stage})…`
}

/** 固定并发度工作池：按数组顺序拉取任务并执行，任意任务抛错即中止后续拉取。 */
export async function executeConcurrentQueue<T>(
  items: T[],
  concurrency: number,
  worker: (item: T) => Promise<void>,
): Promise<void> {
  if (items.length === 0) return
  const width = Math.max(1, Math.min(Math.floor(concurrency), items.length))
  let cursor = 0
  let aborted = false
  const runners = Array.from({ length: width }, async () => {
    while (!aborted) {
      const idx = cursor
      cursor += 1
      if (idx >= items.length) return
      try {
        await worker(items[idx])
      } catch (err) {
        aborted = true
        throw err
      }
    }
  })
  await Promise.all(runners)
}

export async function pollMarketBundleUntilReady(opts: {
  bundleId: string
  initialResult: MarketUploadResult
  fetchDetail: (bundleId: string) => Promise<MarketUploadResult>
  sleep: (ms: number) => Promise<void>
  intervalMs?: number
  maxAttempts?: number
  onProgress?: (res: MarketUploadResult) => void
}): Promise<MarketUploadResult> {
  const intervalMs = opts.intervalMs ?? 1500
  const maxAttempts = opts.maxAttempts ?? 1200
  let current = opts.initialResult
  opts.onProgress?.(current)

  for (let attempt = 0; attempt < maxAttempts; attempt++) {
    const st = (current.status ?? '').trim().toLowerCase()
    if (st === 'failed') {
      throw new Error(current.error_text || '离线包异步解析失败')
    }
    if (st !== 'parsing' && st !== 'uploading' && st !== 'pending' && st !== 'assembling') {
      return current
    }
    await opts.sleep(intervalMs)
    current = await opts.fetchDetail(opts.bundleId)
    opts.onProgress?.(current)
  }
  throw new Error('离线包后台解析超时，请稍后在应用目录刷新确认')
}

export function isStackApp(
  app?: Pick<MarketAppSummary, 'app_type' | 'runtime_type'> | null,
  charts: Array<Pick<MarketChartVersion, 'package_kind' | 'package_format' | 'stack_spec'>> = [],
): boolean {
  if ((app?.app_type ?? '').trim().toLowerCase() === 'stack') return true
  return charts.some(
    (c) =>
      (c.package_kind ?? '').trim().toLowerCase() === 'stack' ||
      (c.package_format ?? '').trim().toLowerCase() === 'stack' ||
      Boolean(c.stack_spec && Array.isArray(c.stack_spec.steps) && c.stack_spec.steps.length > 0),
  )
}

interface ExprToken {
  type: 'ident' | 'str' | 'num' | 'bool' | 'op' | 'lparen' | 'rparen'
  value: string | number | boolean
}

function tokenizeStackExpr(raw: string): ExprToken[] {
  const tokens: ExprToken[] = []
  let i = 0
  while (i < raw.length) {
    const ch = raw[i]
    if (/\s/.test(ch)) {
      i += 1
      continue
    }
    if (ch === '(') {
      tokens.push({ type: 'lparen', value: '(' })
      i += 1
      continue
    }
    if (ch === ')') {
      tokens.push({ type: 'rparen', value: ')' })
      i += 1
      continue
    }
    const two = raw.slice(i, i + 2)
    if (two === '&&' || two === '||' || two === '==' || two === '!=' || two === '<=' || two === '>=') {
      tokens.push({ type: 'op', value: two })
      i += 2
      continue
    }
    if (ch === '!' || ch === '<' || ch === '>') {
      tokens.push({ type: 'op', value: ch })
      i += 1
      continue
    }
    if (ch === '"' || ch === "'") {
      const quote = ch
      i += 1
      let str = ''
      while (i < raw.length && raw[i] !== quote) {
        if (raw[i] === '\\' && i + 1 < raw.length) {
          i += 1
        }
        str += raw[i]
        i += 1
      }
      i += 1
      tokens.push({ type: 'str', value: str })
      continue
    }
    if (ch === '$' && raw[i + 1] === '{') {
      const endIdx = raw.indexOf('}', i + 2)
      const path = endIdx >= 0 ? raw.slice(i + 2, endIdx).trim() : raw.slice(i + 2).trim()
      tokens.push({ type: 'ident', value: path })
      i = endIdx >= 0 ? endIdx + 1 : raw.length
      continue
    }
    const numMatch = /^-?\d+(?:\.\d+)?/.exec(raw.slice(i))
    if (numMatch && (ch !== '-' || tokens.length === 0 || tokens[tokens.length - 1].type === 'op' || tokens[tokens.length - 1].type === 'lparen')) {
      tokens.push({ type: 'num', value: Number(numMatch[0]) })
      i += numMatch[0].length
      continue
    }
    const wordMatch = /^[A-Za-z_][A-Za-z0-9_.]*/.exec(raw.slice(i))
    if (wordMatch) {
      const word = wordMatch[0]
      if (word === 'true') tokens.push({ type: 'bool', value: true })
      else if (word === 'false') tokens.push({ type: 'bool', value: false })
      else tokens.push({ type: 'ident', value: word })
      i += word.length
      continue
    }
    i += 1
  }
  return tokens
}

function resolveExprPath(
  path: string,
  values: Record<string, unknown>,
  envHints?: Partial<Pick<MarketClusterEnvHints, 'node_count' | 'master_ip' | 'default_storage_class' | 'pull_registry'>> | null,
): unknown {
  if (path.startsWith('params.')) {
    return values[path.slice('params.'.length)]
  }
  if (path === 'cluster.node_count') return envHints?.node_count ?? 1
  if (path === 'cluster.master_ip') return envHints?.master_ip ?? ''
  if (path === 'cluster.default_storage_class') {
    return envHints?.default_storage_class || ''
  }
  if (path === 'cluster.pull_registry') return envHints?.pull_registry ?? ''
  return values[path]
}

function isTruthyValue(v: unknown): boolean {
  if (v === null || v === undefined || v === false || v === 0 || v === '') return false
  if (typeof v === 'string') {
    const low = v.trim().toLowerCase()
    if (low === '' || low === 'false' || low === '0') return false
  }
  return true
}

export function evalStackConditionExpr(
  expr: string | undefined | null,
  values: Record<string, unknown>,
  envHints?: Partial<Pick<MarketClusterEnvHints, 'node_count' | 'master_ip' | 'default_storage_class' | 'pull_registry'>> | null,
): boolean {
  const trimmed = (expr ?? '').trim()
  if (!trimmed) return true
  const tokens = tokenizeStackExpr(trimmed)
  if (tokens.length === 0) return true
  let pos = 0

  const peek = () => tokens[pos]
  const consume = () => {
    const t = tokens[pos]
    pos += 1
    return t
  }

  const parsePrimary = (): unknown => {
    const t = peek()
    if (!t) return false
    if (t.type === 'lparen') {
      consume()
      const inner = parseOr()
      if (peek()?.type === 'rparen') consume()
      return inner
    }
    if (t.type === 'ident') {
      consume()
      return resolveExprPath(String(t.value), values, envHints)
    }
    if (t.type === 'str' || t.type === 'num' || t.type === 'bool') {
      consume()
      return t.value
    }
    return false
  }

  const parseUnary = (): unknown => {
    const t = peek()
    if (t?.type === 'op' && t.value === '!') {
      consume()
      return !isTruthyValue(parseUnary())
    }
    return parsePrimary()
  }

  const parseCompare = (): unknown => {
    const left = parseUnary()
    const t = peek()
    if (t?.type === 'op' && (t.value === '==' || t.value === '!=' || t.value === '<' || t.value === '<=' || t.value === '>' || t.value === '>=')) {
      consume()
      const right = parseUnary()
      switch (t.value) {
        case '==':
          return left == right
        case '!=':
          return left != right
        case '<':
          return Number(left) < Number(right)
        case '<=':
          return Number(left) <= Number(right)
        case '>':
          return Number(left) > Number(right)
        case '>=':
          return Number(left) >= Number(right)
      }
    }
    return left
  }

  const parseAnd = (): unknown => {
    let left = parseCompare()
    while (peek()?.type === 'op' && peek()?.value === '&&') {
      consume()
      const right = parseCompare()
      left = isTruthyValue(left) && isTruthyValue(right)
    }
    return left
  }

  const parseOr = (): unknown => {
    let left = parseAnd()
    while (peek()?.type === 'op' && peek()?.value === '||') {
      consume()
      const right = parseAnd()
      left = isTruthyValue(left) || isTruthyValue(right)
    }
    return left
  }

  return isTruthyValue(parseOr())
}

/** 安全求值 Stack 参数的 `when` 条件表达式（例如 `"${params.enable_otel_java}"`）。 */
export function isParamVisible(
  param: Pick<MarketStackParamSpec, 'when'>,
  values: Record<string, unknown>,
  envHints?: Partial<Pick<MarketClusterEnvHints, 'node_count' | 'master_ip' | 'default_storage_class' | 'pull_registry'>> | null,
): boolean {
  if (!param.when || !param.when.trim()) return true
  return evalStackConditionExpr(param.when, values, envHints)
}

export function resolveStackDefaultValue(
  rawDefault: unknown,
  envHints?: Partial<Pick<MarketClusterEnvHints, 'node_count' | 'master_ip' | 'default_storage_class' | 'storage_classes' | 'pull_registry'>> | null,
): unknown {
  if (typeof rawDefault !== 'string') return rawDefault
  const trimmed = rawDefault.trim()
  const fallbackSc = envHints?.default_storage_class || envHints?.storage_classes?.[0] || ''
  if (trimmed === '${cluster.master_ip}') return envHints?.master_ip ?? ''
  if (trimmed === '${cluster.default_storage_class}') return fallbackSc
  if (trimmed === '${cluster.node_count}') return envHints?.node_count ?? 1
  if (trimmed === '${cluster.pull_registry}') return envHints?.pull_registry ?? ''
  return rawDefault
    .replace(/\$\{cluster\.master_ip\}/g, envHints?.master_ip ?? '')
    .replace(/\$\{cluster\.default_storage_class\}/g, fallbackSc)
    .replace(/\$\{cluster\.node_count\}/g, String(envHints?.node_count ?? 1))
    .replace(/\$\{cluster\.pull_registry\}/g, envHints?.pull_registry ?? '')
}

export const REDACTED_SECRET_PLACEHOLDER = '******'

export function buildInitialStackParams(
  spec?: Pick<MarketStackSpec, 'parameters'> | null,
  envHints?: Partial<Pick<MarketClusterEnvHints, 'node_count' | 'master_ip' | 'default_storage_class' | 'storage_classes' | 'pull_registry'>> | null,
  existingParams?: Record<string, unknown> | null,
): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const param of spec?.parameters ?? []) {
    const existing = existingParams?.[param.name]
    if (existing !== undefined) {
      if (param.type === 'secret' && existing === REDACTED_SECRET_PLACEHOLDER) {
        out[param.name] = ''
      } else {
        out[param.name] = existing
      }
      continue
    }
    if (param.default !== undefined && param.default !== null) {
      out[param.name] = resolveStackDefaultValue(param.default, envHints)
      continue
    }
    if (param.type === 'boolean') out[param.name] = false
    else if (param.type === 'number') out[param.name] = undefined
    else if (param.type === 'storage_class') {
      out[param.name] = envHints?.default_storage_class || envHints?.storage_classes?.[0] || ''
    } else {
      out[param.name] = ''
    }
  }
  return out
}

export function getConditionalValuesNotes(
  spec?: Pick<MarketStackSpec, 'steps'> | null,
  envHints?: Partial<Pick<MarketClusterEnvHints, 'node_count' | 'master_ip' | 'default_storage_class' | 'pull_registry'>> | null,
  values: Record<string, unknown> = {},
): string[] {
  const notes: string[] = []
  for (const step of spec?.steps ?? []) {
    if (step.enabled_when && !evalStackConditionExpr(step.enabled_when, values, envHints)) {
      continue
    }
    for (const cv of step.conditional_values ?? []) {
      if (evalStackConditionExpr(cv.when, values, envHints)) {
        const kv = Object.entries(cv.set ?? {})
          .map(([k, v]) => `${k}=${JSON.stringify(v)}`)
          .join(', ')
        if (kv) {
          notes.push(`${step.id}: 条件 ${cv.when} 命中 → ${kv}`)
        }
      }
    }
  }
  return notes
}

export function normalizeStackInstanceView(
  raw: Partial<MarketStackInstanceView> | null | undefined,
): MarketStackInstanceView {
  const steps = Array.isArray(raw?.steps)
    ? raw.steps.map((s) => ({
        ...s,
        applied_objects: Array.isArray(s.applied_objects) ? s.applied_objects : [],
      }))
    : []
  return {
    id: raw?.id ?? '',
    cluster: raw?.cluster ?? '',
    namespace: raw?.namespace ?? '',
    instance_name: raw?.instance_name ?? '',
    app_id: raw?.app_id ?? '',
    app_slug: raw?.app_slug,
    display_name: raw?.display_name,
    chart_version_id: raw?.chart_version_id ?? '',
    chart_version: raw?.chart_version ?? '',
    params: raw?.params && typeof raw.params === 'object' ? raw.params : {},
    status: raw?.status ?? 'pending',
    current_step: raw?.current_step,
    last_task_id: raw?.last_task_id,
    last_error: raw?.last_error,
    created_by: raw?.created_by ?? '',
    created_at: raw?.created_at ?? '',
    updated_at: raw?.updated_at ?? '',
    steps,
  }
}

export type StackStatusDotKind = 'ready' | 'running' | 'warning' | 'error' | 'muted' | 'unknown'

export const STACK_STEP_STATUS_META: Record<
  string,
  { label: string; dotKind: StackStatusDotKind; tagColor: string }
> = {
  succeeded: { label: '已完成', dotKind: 'ready', tagColor: 'success' },
  running: { label: '执行中', dotKind: 'running', tagColor: 'processing' },
  failed: { label: '失败', dotKind: 'error', tagColor: 'error' },
  skipped: { label: '已跳过', dotKind: 'muted', tagColor: 'default' },
  pending: { label: '等待中', dotKind: 'unknown', tagColor: 'default' },
}

export const STACK_INSTANCE_STATUS_META: Record<
  string,
  { label: string; dotKind: StackStatusDotKind; tagColor: string }
> = {
  deployed: { label: '运行中', dotKind: 'ready', tagColor: 'success' },
  installing: { label: '安装中', dotKind: 'running', tagColor: 'processing' },
  upgrading: { label: '升级中', dotKind: 'running', tagColor: 'processing' },
  rolling_back: { label: '回滚中', dotKind: 'warning', tagColor: 'warning' },
  failed: { label: '部署失败', dotKind: 'error', tagColor: 'error' },
  uninstalling: { label: '卸载中', dotKind: 'warning', tagColor: 'warning' },
  uninstalled: { label: '已卸载', dotKind: 'muted', tagColor: 'default' },
}

export function isTerminalStackStatus(status?: string | null): boolean {
  const st = (status ?? '').trim().toLowerCase()
  return st === 'deployed' || st === 'failed' || st === 'uninstalled'
}

export interface StackStepProgressSummary {
  total: number
  activeTotal: number
  succeeded: number
  skipped: number
  failed: number
  running: number
  percent: number
  shortText: string
  detailText: string
}

/** 汇总 Stack 步骤进度：仅统计实际启用步骤（排除 skipped），避免未启用步骤计入完成进度误导排障。 */
export function summarizeStackStepProgress(
  steps?: ReadonlyArray<{ status?: string | null }> | null,
  instanceStatus?: string | null,
): StackStepProgressSummary {
  const list = steps ?? []
  let succeeded = 0
  let skipped = 0
  let failed = 0
  let running = 0
  for (const s of list) {
    switch ((s?.status ?? '').trim().toLowerCase()) {
      case 'succeeded':
        succeeded++
        break
      case 'skipped':
        skipped++
        break
      case 'failed':
        failed++
        break
      case 'running':
        running++
        break
    }
  }
  const total = list.length
  const activeTotal = Math.max(0, total - skipped)
  const inst = (instanceStatus ?? '').trim().toLowerCase()
  let percent = 0
  if (inst === 'deployed') {
    percent = 100
  } else if (activeTotal > 0 && (succeeded > 0 || running > 0)) {
    const raw = Math.round(((succeeded + (running > 0 ? 0.5 : 0)) / activeTotal) * 100)
    percent = Math.min(99, Math.max(5, raw))
  }
  const shortText = total === 0 ? '—' : `${succeeded}/${activeTotal} 步`
  const detailText = skipped > 0 && total > 0 ? `${shortText} · 跳过 ${skipped}` : shortText
  return { total, activeTotal, succeeded, skipped, failed, running, percent, shortText, detailText }
}
