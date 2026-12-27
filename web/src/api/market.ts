// 应用市场 API 客户端与 DTO 契约，对接 /api/market/* 后端端点。
import { authHeaders, redirectOnUnauthorized } from './auth'
import { ApiError, rawGet, rawSend } from './client'
import { envelopeError } from './envelope'
import type { MarketStackSpec } from './marketStack'
import {
  DEFAULT_CHUNK_MAX_ATTEMPTS,
  retryChunkPartUpload,
  shouldCleanupChunkUploadOnError,
} from '../lib/marketModel'
import {
  clearUploadResumeRecord,
  executeConcurrentQueue,
  extractUploadedPartNumbers,
  matchResumableUploadSession,
  pollMarketBundleUntilReady,
  readUploadResumeRecord,
  writeUploadResumeRecord,
} from '../lib/marketStackModel'

export interface MarketStatus {
  ready: boolean
  postgres_ready: boolean
  s3_ready: boolean
  bucket: string
  reason?: string
}

export type MarketAppType = 'helm' | 'image' | 'bundle' | 'tool_image' | string

export type MarketRuntimeType = 'k8s' | 'binary' | 'tool_image'

export interface MarketAppSummary {
  id: string
  app_id?: string
  slug?: string
  name?: string
  display_name: string
  category: string
  app_type?: MarketAppType
  runtime_type?: MarketRuntimeType | string
  package_kind?: string
  description?: string
  icon_url?: string
  home_url?: string
  latest_chart_version?: string
  latest_version?: string
  latest_app_version?: string
  default_namespace?: string
  chart_count?: number
  image_count?: number
  release_count?: number
  stack_instance_count?: number
  storage_bytes?: number
  image_archive_count?: number
  soonest_expire_at?: string
  evicted_image_count?: number
  pinned_archive_count?: number
  step_count?: number
  variant_count?: number
  labels?: string[]
  status?: string
  updated_at?: string
  created_at?: string
}

export interface MarketFlywayHookSpec {
  enabled: boolean
  dialect?: string
  default_database?: string
  tool_image_hint?: string
  sql_count: number
  sql_files: string[]
  has_upgrade_info?: boolean
}

export interface MarketNacosHookSpec {
  enabled: boolean
  default_namespace?: string
  default_group?: string
  config_files: string[]
}

export interface MarketBundleHooksSpec {
  flyway?: MarketFlywayHookSpec | null
  nacos?: MarketNacosHookSpec | null
  hooks_object_key?: string
}

export interface MarketBinaryMiddlewareSpec {
  middleware_type: string
  service_ports: number[]
  restart_mode?: string
  restart_units?: string[]
}

export interface MarketBundlePreflightSpec {
  required_node_labels?: string[]
  detected_storage_classes?: string[]
  detected_rbac_resources?: string[]
}

export interface MarketUploadVariantInfo {
  variant: string
  variant_label?: string
  chart_version: string
  app_version?: string
  chart_path?: string
  digest?: string
  package_format?: string
}

export interface MarketChartVersion {
  id?: string
  app_id: string
  version: string
  app_version: string
  variant?: string
  variant_label?: string
  package_format?: string
  package_kind?: string
  stack_spec?: MarketStackSpec | null
  stack_assets_key?: string
  description?: string
  digest?: string
  chart_size?: number
  status: 'active' | 'deprecated' | 'ready' | 'syncing' | 'failed' | string
  readme_md?: string
  default_values_yaml?: string
  values_yaml?: string
  values_schema_json?: string
  questions_yaml?: string
  deploy_defaults?: Record<string, unknown> | null
  hooks_spec?: MarketBundleHooksSpec | null
  binary_spec?: MarketBinaryMiddlewareSpec | null
  preflight_spec?: MarketBundlePreflightSpec | null
  source_registries?: string[]
  namespace_value_key?: string
  changelog?: string
  created_by?: string
  created_at?: string
  updated_at?: string
}

export interface MarketImageSyncRecord {
  id?: string
  image_id?: string
  artifact_id?: string
  cluster: string
  registry_endpoint?: string
  target_image: string
  digest?: string
  status: 'pending' | 'syncing' | 'synced' | 'failed' | string
  progress_pct?: number
  error_text?: string
  synced_at?: string
  updated_at?: string
}

export interface MarketImageArtifact {
  id: string
  app_id?: string
  chart_version?: string
  chart_version_id?: string
  source_image?: string
  image_name: string
  image_tag: string
  registry_repo?: string
  digest: string
  arch: string
  os: string
  size?: number
  tar_size?: number
  tar_object_key?: string
  tar_status?: 'stored' | 'pinned' | 'evicted' | string
  tar_evicted_at?: string
  last_used_at?: string
  expires_at?: string
  shared_count?: number
  index_digest?: string
  status?: string
  sync_records?: MarketImageSyncRecord[]
  created_at?: string
}

export interface MarketReleaseItem {
  id?: string
  cluster: string
  namespace: string
  release_name: string
  app_id: string
  app_display_name?: string
  chart_name?: string
  chart_version: string
  variant?: string
  app_version?: string
  latest_chart_version?: string
  latest_app_version?: string
  has_chart_update?: boolean
  has_image_update?: boolean
  current_image_ref?: string
  revision: number
  status: string
  values_yaml?: string
  owner_stack_instance_id?: string
  owner_stack_name?: string
  last_task_id?: string
  last_error?: string
  updated_at?: string
}

export interface AdoptableHelmRelease {
  cluster: string
  namespace: string
  release_name: string
  chart: string
  chart_version: string
  app_version?: string
  revision: number
  status: string
  suggested_app_id?: string
  updated?: string
}

export interface MarketAppDetailResp {
  app: MarketAppSummary
  charts: MarketChartVersion[]
  images: MarketImageArtifact[]
  releases: MarketReleaseItem[]
  readme_md: string
}

export interface MarketChartDetailResp {
  chart: MarketChartVersion
  default_values_yaml: string
  values_schema_json?: string
  questions_yaml?: string
  readme_md?: string
  images: MarketImageArtifact[]
  deploy_defaults?: Record<string, unknown> | null
}

export type MarketChangeType = 'new_app' | 'chart_upgrade' | 'image_only' | 'duplicate' | string

export interface MarketUploadResult {
  bundle_id: string
  status?: string
  outcome?: MarketChangeType
  app_id: string
  app_slug?: string
  file_name?: string
  change_type: MarketChangeType
  runtime_type?: string
  package_format?: string
  package_kind?: string
  parse_stage?: string
  progress_pct?: number
  error_text?: string
  stack_spec?: MarketStackSpec | null
  chart_version?: string
  app_version?: string
  variants?: MarketUploadVariantInfo[]
  hooks_detected?: MarketBundleHooksSpec | null
  binary_spec?: MarketBinaryMiddlewareSpec | null
  images: MarketImageArtifact[]
  deploy_defaults?: Record<string, unknown> | null
  deploy_hints?: Record<string, unknown> | null
  warnings: string[]
  already_exists: boolean
  rehydrated_count?: number
  sha256?: string
  size_bytes?: number
  created_at?: string
}

export interface MarketUploadMetadata {
  app_id?: string
  display_name?: string
  category?: string
  app_type?: string
  runtime_type?: string
  variant?: string
  bundle_version?: string
  chart_path?: string
  changelog?: string
  source_system?: string
  dry_run?: boolean
}

export interface MarketChunkInitResp {
  upload_id: string
  part_size: number
  total_parts: number
  uploaded_parts?: Array<{ part_number?: number; part_num?: number } | number>
  expires_at: string
}

export interface MarketUploadSessionResp {
  upload_id?: string
  id?: string
  bundle_id?: string
  file_name: string
  file_size?: number
  total_size?: number
  part_size?: number
  chunk_size?: number
  total_parts: number
  uploaded_parts?: Array<{ part_number?: number; part_num?: number; etag?: string; size?: number } | number>
  uploaded_bytes?: number
  status: 'active' | 'assembling' | 'completed' | 'aborted' | 'expired' | 'failed' | string
  error_text?: string
  expires_at?: string
}

export interface MarketChunkPartResp {
  upload_id: string
  part_num: number
  size: number
  etag: string
}

export type MarketRegistryType = 'zot' | 'docker_registry' | 'harbor'

export interface ClusterRegistryView {
  cluster: string
  registry_type: MarketRegistryType | string
  push_endpoint: string
  pull_registry: string
  resolve_ip: string
  insecure_http: boolean
  username: string
  has_password: boolean
  project_prefix: string
  auto_detected: boolean
  source: string
}

export interface ClusterRegistryUpdateReq {
  cluster?: string
  registry_type: string
  push_endpoint: string
  pull_registry: string
  resolve_ip?: string
  insecure_http: boolean
  username?: string
  password?: string
  keep_existing_password?: boolean
  project_prefix?: string
}

export interface RegistryTestResult {
  ok: boolean
  latency_ms: number
  registry_type: string
  resolved_ip?: string
  detail: string
}

export type MarketDeployMode = 'install' | 'upgrade_image' | 'upgrade_chart' | 'patch_values'

export interface MarketFlywayHookInput {
  enabled: boolean
  db_host: string
  db_port: number
  db_name: string
  db_user: string
  db_password: string
  tool_image?: string
}

export interface MarketNacosHookInput {
  enabled: boolean
  servers?: string[]
  namespace?: string
  group?: string
  username?: string
  password?: string
  overwrite_policy?: 'skip_existing' | 'overwrite' | string
  db_host?: string
  db_port?: number
  db_name?: string
  db_user?: string
  db_password?: string
}

export interface MarketDeployHooksInput {
  flyway?: MarketFlywayHookInput
  nacos?: MarketNacosHookInput
}

export interface MarketResolvedImage {
  source_image: string
  target_image: string
  workload: string
  container: string
  rewritten: boolean
  matched_by: 'artifact' | 'override' | 'registry_prefix' | 'unchanged' | string
  sync_source?: 'target_cached' | 's3_archive' | 'registry_copy' | 'evicted_unavailable' | string
  source_cluster?: string
}

export interface MarketHooksPreview {
  flyway_ready: boolean
  flyway_sql_count: number
  flyway_warnings: string[]
  nacos_config_count: number
  nacos_target_namespace: string
  nacos_target_group: string
  nacos_warnings: string[]
}

export interface MarketPreviewReq {
  mode: MarketDeployMode
  cluster?: string
  namespace: string
  release_name: string
  app_id: string
  chart_version?: string
  variant?: string
  image_id?: string
  image_tag?: string
  image_overrides?: Record<string, string>
  auto_sync_all_images?: boolean
  rewrite_values_registry?: boolean
  values_yaml?: string
  hooks?: MarketDeployHooksInput
  update_image_on_chart_upgrade?: boolean
  upgrade_crds?: boolean
  expected_revision?: number
}

export interface MarketPreflightCheck {
  name: string
  status: 'pass' | 'warn' | 'fail' | string
  message: string
}

export interface MarketCrdDiff {
  name: string
  action: 'create' | 'update' | 'unchanged' | string
  diff?: string
}

export interface MarketPreviewResp {
  values_diff: string
  manifest_diff: string
  effective_values_yaml: string
  drift_warnings: string[]
  preflight_checks: MarketPreflightCheck[]
  crd_diffs: MarketCrdDiff[]
  schema_errors: string[]
  target_image_ref: string
  resolved_images?: MarketResolvedImage[]
  rewritten_image_count?: number
  required_rbac_resources?: string[]
  hook_preview?: MarketHooksPreview | null
}

export interface MarketDeployReq {
  cluster?: string
  namespace: string
  release_name: string
  app_id: string
  chart_version?: string
  variant?: string
  image_id?: string
  image_tag?: string
  image_overrides?: Record<string, string>
  auto_sync_all_images?: boolean
  rewrite_values_registry?: boolean
  values_yaml?: string
  hooks?: MarketDeployHooksInput
  update_image_on_chart_upgrade?: boolean
  upgrade_crds?: boolean
  atomic?: boolean
  expected_revision?: number
}

export interface MarketToolImageOption {
  id?: string
  image_id?: string
  app_id?: string
  app_slug?: string
  image_name?: string
  image_tag?: string
  tag?: string
  source_image?: string
  target_image?: string
  ref?: string
  label?: string
}

export interface MarketClusterEnvHints {
  cluster: string
  storage_classes: string[]
  default_storage_class: string
  node_label_keys: string[]
  node_count?: number
  master_ip?: string
  detected_nacos_servers: string[]
  tool_images: Array<string | MarketToolImageOption>
  pull_registry: string
}

export interface MarketSyncAllImagesReq {
  cluster?: string
  chart_version_id?: string
  variant?: string
}

export interface MarketSyncAllImagesResp {
  total: number
  synced: number
  failed: number
  records: MarketImageSyncRecord[]
}

export interface MarketTaskRef {
  task_id: string
  status: string
}

export interface MarketReleaseTask {
  id: string
  task_id?: string
  cluster: string
  namespace: string
  release_name: string
  app_id: string
  chart_version?: string
  target_version?: string
  action: string
  mode?: string
  status: 'pending' | 'running' | 'succeeded' | 'failed' | 'cancelled' | string
  stage?: string
  progress_pct?: number
  logs?: string[]
  message?: string
  error_text?: string
  revision?: number
  started_at?: string
  finished_at?: string
  created_at?: string
  updated_at?: string
}

export interface UploadProgressInfo {
  loaded: number
  total: number
  percent: number
  phase: 'uploading' | 'assembling' | 'parsing'
  stage?: string
  currentPart?: number
  totalParts?: number
  resumedParts?: number
}

export const MARKET_CHUNK_THRESHOLD_BYTES = 50 * 1024 * 1024
export const MARKET_CHUNK_SIZE_BYTES = 16 * 1024 * 1024

export const getMarketStatus = () => rawGet<MarketStatus>('/api/market/status')

export const getMarketApps = (params?: { keyword?: string; category?: string; app_type?: string }) =>
  rawGet<{ items: MarketAppSummary[]; total: number }>('/api/market/apps', params)

export const getMarketAppDetail = (appId: string) =>
  rawGet<MarketAppDetailResp>(`/api/market/apps/${encodeURIComponent(appId)}`)

export const deleteMarketApp = (appId: string, force = false) =>
  rawSend<{ deleted: boolean }>('DELETE', `/api/market/apps/${encodeURIComponent(appId)}`, undefined, {
    force: force ? 'true' : undefined,
  })

export const getMarketChartDetail = (appId: string, version: string, variant?: string) =>
  rawGet<MarketChartDetailResp>(
    `/api/market/apps/${encodeURIComponent(appId)}/charts/${encodeURIComponent(version)}`,
    { variant: variant?.trim() || undefined },
  )

export const updateMarketChartStatus = (
  appId: string,
  version: string,
  status: 'active' | 'deprecated',
  variant?: string,
) =>
  rawSend<MarketChartVersion>(
    'PUT',
    `/api/market/apps/${encodeURIComponent(appId)}/charts/${encodeURIComponent(version)}/status`,
    { status, variant: variant?.trim() || undefined },
    { variant: variant?.trim() || undefined },
  )

export const getMarketAppImages = (appId: string) =>
  rawGet<{ items: MarketImageArtifact[]; total: number }>(
    `/api/market/apps/${encodeURIComponent(appId)}/images`,
  )

export const syncMarketImage = (imageId: string, cluster?: string) =>
  rawSend<MarketImageSyncRecord>('POST', `/api/market/images/${encodeURIComponent(imageId)}/sync`, { cluster })

export const syncAllMarketAppImages = (appId: string, body: MarketSyncAllImagesReq) =>
  rawSend<MarketSyncAllImagesResp>('POST', `/api/market/apps/${encodeURIComponent(appId)}/images/sync-all`, body)

export const getMarketClusterEnvHints = (cluster?: string) =>
  rawGet<MarketClusterEnvHints>('/api/market/clusters/env-hints', { cluster: cluster || undefined })

export const getClusterRegistry = (cluster?: string) =>
  rawGet<ClusterRegistryView>('/api/market/registries', { cluster })

export const updateClusterRegistry = (req: ClusterRegistryUpdateReq) =>
  rawSend<ClusterRegistryView>('PUT', '/api/market/registries', req)

export const testClusterRegistry = (req: Partial<ClusterRegistryUpdateReq> | { cluster?: string }) =>
  rawSend<RegistryTestResult>('POST', '/api/market/registries/test', req)

export const getMarketReleases = (params?: { cluster?: string; namespace?: string; app_id?: string }) =>
  rawGet<{ items: MarketReleaseItem[]; adoptable: AdoptableHelmRelease[]; total: number }>(
    '/api/market/releases',
    params,
  )

export const adoptMarketRelease = (req: {
  cluster?: string
  namespace: string
  release_name: string
  app_id: string
}) => rawSend<MarketReleaseItem>('POST', '/api/market/releases/adopt', req)

export const previewMarketRelease = (req: MarketPreviewReq) =>
  rawSend<MarketPreviewResp>('POST', '/api/market/releases/preview', req)

export const installMarketRelease = (req: MarketDeployReq) =>
  rawSend<MarketTaskRef>('POST', '/api/market/releases/install', req)

export const upgradeMarketImage = (req: MarketDeployReq) =>
  rawSend<MarketTaskRef>('POST', '/api/market/releases/upgrade-image', req)

export const upgradeMarketChart = (req: MarketDeployReq) =>
  rawSend<MarketTaskRef>('POST', '/api/market/releases/upgrade-chart', req)

export const patchMarketValues = (req: MarketDeployReq) =>
  rawSend<MarketTaskRef>('POST', '/api/market/releases/patch-values', req)

export const getMarketTasks = (params?: {
  cluster?: string
  namespace?: string
  release_name?: string
  limit?: number
}) => rawGet<{ items: MarketReleaseTask[]; total: number }>('/api/market/tasks', params)

export const getMarketTask = (taskId: string) =>
  rawGet<MarketReleaseTask>(`/api/market/tasks/${encodeURIComponent(taskId.trim())}`)

function parseEnvelopePayload<T>(status: number, text: string): T {
  let body: unknown = null
  if (text) {
    try {
      body = JSON.parse(text)
    } catch {
      body = text
    }
  }
  if (status < 200 || status >= 300) {
    redirectOnUnauthorized(status)
    const rawMsg =
      body && typeof body === 'object' && 'msg' in body
        ? String((body as { msg: unknown }).msg).trim()
        : ''
    let msg = rawMsg || `请求失败 (${status})`
    if (status === 403) {
      if (!rawMsg) {
        msg = '权限不足 (403)：当前账号缺少执行此操作的权限，请联系管理员分配对应角色'
      } else if (!rawMsg.includes('403')) {
        msg = `权限不足 (403)：${rawMsg}`
      }
    }
    throw new ApiError(msg, status)
  }
  const failed = envelopeError(body)
  if (failed) throw new ApiError(failed.msg, failed.code)
  if (body && typeof body === 'object' && 'data' in body) {
    return (body as { data: T }).data
  }
  return body as T
}

function sleepAbortable(ms: number, signal?: AbortSignal): Promise<void> {
  if (!signal) {
    return new Promise((resolve) => window.setTimeout(resolve, ms))
  }
  if (signal.aborted) {
    return Promise.reject(new DOMException('上传已取消', 'AbortError'))
  }
  return new Promise((resolve, reject) => {
    const onAbort = () => {
      window.clearTimeout(timer)
      reject(new DOMException('上传已取消', 'AbortError'))
    }
    const timer = window.setTimeout(() => {
      signal.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    signal.addEventListener('abort', onAbort, { once: true })
  })
}

export interface SingleUploadInput {
  file?: File
  chart?: File
  images?: File[]
  meta?: MarketUploadMetadata
  onProgress?: (info: UploadProgressInfo) => void
  signal?: AbortSignal
}

function sendXhrUpload<T>(opts: {
  method: 'POST' | 'PUT'
  url: string
  body: Document | XMLHttpRequestBodyInit
  contentType?: string
  networkErrorMsg: string
  signal?: AbortSignal
  onProgress?: (ev: ProgressEvent<EventTarget>) => void
  onUploadEnd?: () => void
  onSuccess?: (res: T) => void
}): Promise<T> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open(opts.method, opts.url, true)
    if (opts.contentType) xhr.setRequestHeader('Content-Type', opts.contentType)
    for (const [k, v] of Object.entries(authHeaders())) {
      xhr.setRequestHeader(k, v)
    }

    let settled = false
    const cleanup = () => opts.signal?.removeEventListener('abort', onAbort)
    const onAbort = () => {
      if (settled) return
      settled = true
      cleanup()
      xhr.abort()
      reject(new DOMException('上传已取消', 'AbortError'))
    }
    if (opts.signal) {
      if (opts.signal.aborted) {
        settled = true
        reject(new DOMException('上传已取消', 'AbortError'))
        return
      }
      opts.signal.addEventListener('abort', onAbort, { once: true })
    }

    if (opts.onProgress) {
      xhr.upload.onprogress = (ev) => {
        if (!settled && ev.lengthComputable) opts.onProgress!(ev)
      }
    }
    if (opts.onUploadEnd) {
      xhr.upload.onloadend = () => {
        if (!settled && !opts.signal?.aborted) opts.onUploadEnd!()
      }
    }
    xhr.onload = () => {
      if (settled) return
      settled = true
      cleanup()
      try {
        const res = parseEnvelopePayload<T>(xhr.status, xhr.responseText)
        opts.onSuccess?.(res)
        resolve(res)
      } catch (err) {
        reject(err)
      }
    }
    xhr.onerror = () => {
      if (settled) return
      settled = true
      cleanup()
      reject(new Error(opts.networkErrorMsg))
    }
    xhr.onabort = () => {
      cleanup()
      if (settled) return
      settled = true
      reject(new DOMException('上传已取消', 'AbortError'))
    }
    xhr.send(opts.body)
  })
}

const UPLOAD_META_STRING_KEYS = [
  'app_id', 'display_name', 'category', 'app_type', 'runtime_type',
  'variant', 'bundle_version', 'chart_path', 'changelog',
] as const

/** 单次 Multipart 上传应用包（支持真实 XHR 上传进度与 AbortSignal 取消） */
export function uploadMarketPackage(input: SingleUploadInput): Promise<MarketUploadResult> {
  const fd = new FormData()
  if (input.file) fd.append('file', input.file)
  if (input.chart) fd.append('chart', input.chart)
  for (const img of input.images ?? []) fd.append('images', img)
  const meta = input.meta ?? {}
  for (const k of UPLOAD_META_STRING_KEYS) {
    if (meta[k]) fd.append(k, meta[k])
  }
  fd.append('source_system', meta.source_system ?? 'web_ui')
  if (meta.dry_run) fd.append('dry_run', 'true')

  const totalSize = input.file?.size ?? 0
  return sendXhrUpload<MarketUploadResult>({
    method: 'POST',
    url: '/api/market/packages/upload',
    body: fd,
    networkErrorMsg: '网络异常，上传中断',
    signal: input.signal,
    onProgress: (ev) => {
      const pct = ev.total > 0 ? Math.min(99, Math.round((ev.loaded / ev.total) * 100)) : 0
      input.onProgress?.({ loaded: ev.loaded, total: ev.total, percent: pct, phase: 'uploading' })
    },
    onUploadEnd: () => input.onProgress?.({ loaded: totalSize, total: totalSize, percent: 99, phase: 'parsing' }),
    onSuccess: () => input.onProgress?.({ loaded: totalSize || 1, total: totalSize || 1, percent: 100, phase: 'parsing' }),
  })
}

export interface ChunkedUploadInput {
  file: File
  partSize?: number
  meta?: MarketUploadMetadata
  onProgress?: (info: UploadProgressInfo) => void
  signal?: AbortSignal
}

function uploadPartXhr(
  uploadId: string,
  partNum: number,
  blob: Blob,
  onLoaded: (loadedBytes: number) => void,
  signal?: AbortSignal,
): Promise<MarketChunkPartResp> {
  return sendXhrUpload<MarketChunkPartResp>({
    method: 'PUT',
    url: `/api/market/packages/uploads/${encodeURIComponent(uploadId)}/parts/${encodeURIComponent(String(partNum))}`,
    body: blob,
    contentType: 'application/octet-stream',
    networkErrorMsg: `分片 ${partNum} 上传网络异常`,
    signal,
    onProgress: (ev) => onLoaded(ev.loaded),
  })
}

export const getMarketUploadSession = (uploadId: string) =>
  rawGet<MarketUploadSessionResp>(`/api/market/packages/uploads/${encodeURIComponent(uploadId)}`)

export const getMarketBundleDetail = (bundleId: string) =>
  rawGet<MarketUploadResult>(`/api/market/packages/${encodeURIComponent(bundleId)}`)

export const abortMarketChunkUpload = (uploadId: string) =>
  rawSend<unknown>('DELETE', `/api/market/packages/uploads/${encodeURIComponent(uploadId)}`)

/** 16MB 3 并发分片上传应用包，支持断点续传、单分片 5 次指数退避重试（含 408/409/429/503）、Abort 清理与 202 异步解析轮询 */
export async function uploadMarketPackageChunked(input: ChunkedUploadInput): Promise<MarketUploadResult> {
  const { file, meta = {}, onProgress, signal } = input
  if (signal?.aborted) throw new DOMException('上传已取消', 'AbortError')
  const partSize = input.partSize ?? MARKET_CHUNK_SIZE_BYTES
  const storage = typeof window !== 'undefined' ? window.localStorage : null
  let uploadId = ''
  let effectivePartSize = partSize
  let totalParts = Math.max(1, Math.ceil(file.size / partSize))
  let uploadedSet = new Set<number>()

  const cached = readUploadResumeRecord(storage, file.name, file.size)
  if (cached) {
    const sess = await getMarketUploadSession(cached.upload_id).catch(() => null)
    const plan = matchResumableUploadSession(sess, file.name, file.size, partSize, cached.part_size, cached.total_parts)
    if (plan) {
      uploadId = plan.uploadId
      effectivePartSize = plan.partSize
      totalParts = plan.totalParts
      uploadedSet = plan.uploadedParts
    } else {
      clearUploadResumeRecord(storage, file.name, file.size)
    }
  }
  if (!uploadId) {
    const initResp = await rawSend<MarketChunkInitResp>('POST', '/api/market/packages/uploads/init', {
      filename: file.name, total_size: file.size, part_size: partSize,
      app_id: meta.app_id || undefined, display_name: meta.display_name || undefined,
      category: meta.category || undefined, app_type: meta.app_type || undefined,
      runtime_type: meta.runtime_type || undefined, variant: meta.variant || undefined,
      bundle_version: meta.bundle_version || undefined, chart_path: meta.chart_path || undefined,
      changelog: meta.changelog || undefined, source_system: meta.source_system ?? 'web_ui',
    })
    uploadId = initResp.upload_id
    effectivePartSize = initResp.part_size || partSize
    totalParts = initResp.total_parts || Math.max(1, Math.ceil(file.size / effectivePartSize))
    uploadedSet = extractUploadedPartNumbers(initResp.uploaded_parts)
    writeUploadResumeRecord(storage, file.name, file.size, { upload_id: uploadId, part_size: effectivePartSize, total_parts: totalParts, expires_at: initResp.expires_at })
  }

  const partLoadedBytes = new Map<number, number>()
  const pendingParts: number[] = []
  for (let p = 1; p <= totalParts; p++) {
    const start = (p - 1) * effectivePartSize
    const len = Math.min(file.size, start + effectivePartSize) - start
    if (uploadedSet.has(p)) partLoadedBytes.set(p, len)
    else pendingParts.push(p)
  }
  let completedParts = uploadedSet.size
  const emitUploadProgress = (partNum?: number) => {
    let loaded = 0
    for (const b of partLoadedBytes.values()) loaded += b
    const clamped = Math.min(file.size, loaded)
    onProgress?.({ loaded: clamped, total: file.size, percent: file.size > 0 ? Math.min(96, Math.round((clamped / file.size) * 96)) : 96, phase: 'uploading', currentPart: partNum ?? completedParts, totalParts, resumedParts: uploadedSet.size || undefined })
  }
  if (uploadedSet.size > 0) emitUploadProgress()

  try {
    await executeConcurrentQueue(pendingParts, 3, async (partNum) => {
      if (signal?.aborted) throw new DOMException('上传已取消', 'AbortError')
      const start = (partNum - 1) * effectivePartSize
      const end = Math.min(file.size, start + effectivePartSize)
      const slice = file.slice(start, end)
      await retryChunkPartUpload({
        maxAttempts: DEFAULT_CHUNK_MAX_ATTEMPTS,
        signal,
        sleep: sleepAbortable,
        uploadAttempt: async () => {
          await uploadPartXhr(uploadId, partNum, slice, (partLoaded) => {
            partLoadedBytes.set(partNum, Math.min(end - start, partLoaded))
            emitUploadProgress(partNum)
          }, signal)
          partLoadedBytes.set(partNum, end - start)
          completedParts += 1
          emitUploadProgress(partNum)
        },
      })
    })

    if (signal?.aborted) throw new DOMException('上传已取消', 'AbortError')
    onProgress?.({ loaded: file.size, total: file.size, percent: 98, phase: 'assembling', currentPart: totalParts, totalParts, resumedParts: uploadedSet.size || undefined })
    const result = await rawSend<MarketUploadResult>('POST', `/api/market/packages/uploads/${encodeURIComponent(uploadId)}/complete`, { dry_run: meta.dry_run ?? false })
    clearUploadResumeRecord(storage, file.name, file.size)

    if (result.status === 'parsing' && result.bundle_id) {
      return await pollMarketBundleUntilReady({
        bundleId: result.bundle_id,
        initialResult: result,
        fetchDetail: getMarketBundleDetail,
        sleep: (ms) => sleepAbortable(ms, signal),
        intervalMs: 1500,
        onProgress: (detail) => {
          onProgress?.({
            loaded: file.size,
            total: file.size,
            percent: typeof detail.progress_pct === 'number' ? detail.progress_pct : 50,
            phase: 'parsing',
            stage: detail.parse_stage,
            currentPart: totalParts,
            totalParts,
          })
        },
      })
    }
    onProgress?.({ loaded: file.size, total: file.size, percent: 100, phase: 'parsing', stage: result.parse_stage, currentPart: totalParts, totalParts })
    return result
  } catch (err) {
    if (shouldCleanupChunkUploadOnError(err)) {
      clearUploadResumeRecord(storage, file.name, file.size)
      if (uploadId) await abortMarketChunkUpload(uploadId).catch(() => undefined)
    }
    throw err
  }
}

/** 自动路由：单文件 > 50MB 切换 16MB 分片上传，否则使用单次 Multipart */
export function uploadPackageSmart(input: SingleUploadInput): Promise<MarketUploadResult> {
  if (input.file && !input.chart && !(input.images && input.images.length > 0)) {
    if (input.file.size > MARKET_CHUNK_THRESHOLD_BYTES) {
      return uploadMarketPackageChunked({
        file: input.file,
        partSize: MARKET_CHUNK_SIZE_BYTES,
        meta: input.meta,
        onProgress: input.onProgress,
        signal: input.signal,
      })
    }
  }
  return uploadMarketPackage(input)
}
