// 应用市场多组件 Stack 编排 API 客户端与 DTO 契约，对接 /api/market/stacks/* 后端端点。
import { rawGet, rawSend } from './client'
import type { MarketClusterEnvHints, MarketPreflightCheck, MarketResolvedImage } from './market'
import { normalizeStackInstanceView } from '../lib/marketStackModel'

export { normalizeStackInstanceView }
export type { MarketResolvedImage }

export interface MarketStackMetadata {
  app_slug: string
  display_name: string
  version: string
  app_version: string
  category: string
  description: string
  changelog?: string
  default_namespace?: string
  min_kube_version?: string
}

export interface MarketStackConflictSpec {
  type: string
  namespace: string
  release_names?: string[]
  action: 'warn' | 'block' | string
  allow_guided_cleanup?: boolean
  message: string
}

export interface MarketStackConflictMatch {
  type: string
  namespace: string
  release_names?: string[]
  action: 'warn' | 'block' | string
  allow_guided_cleanup?: boolean
  message: string
  existing_releases?: string[]
}

export interface MarketStackPreflight {
  requires_cluster_admin?: boolean
  min_nodes?: number
  recommended_nodes?: number
  required_storage_classes?: string[]
  required_node_labels?: string[]
  conflicts?: MarketStackConflictSpec[]
}

export type MarketStackParamType = 'string' | 'boolean' | 'number' | 'storage_class' | 'secret' | string

export interface MarketStackParamSpec {
  name: string
  label: string
  type: MarketStackParamType
  required?: boolean
  default?: unknown
  when?: string
  description?: string
}

export interface MarketStackImageArchiveSpec {
  file: string
  arch?: string
  image_count?: number
  steps?: string[]
  note?: string
}

export interface MarketStackImagesSpec {
  source_registries?: string[]
  archives?: MarketStackImageArchiveSpec[]
}

export interface MarketStackConditionalValues {
  when: string
  set: Record<string, unknown>
}

export interface MarketStackWaitCondition {
  apiVersion?: string
  kind: string
  name?: string
  names?: string[]
  status?: string
  condition?: string
}

export interface MarketStackWaitSpec {
  timeout?: string
  conditions?: MarketStackWaitCondition[]
}

export interface MarketStackStepSpec {
  id: string
  type: 'helm' | 'kustomize' | 'manifest' | string
  depends_on?: string[]
  enabled_when?: string
  release_name?: string
  chart_path?: string
  path?: string
  namespace?: string
  create_namespace?: boolean
  upgrade_crds?: boolean
  timeout?: string
  value_bindings?: Record<string, string>
  conditional_values?: MarketStackConditionalValues[]
  template_vars?: Record<string, string>
  wait?: MarketStackWaitSpec | null
}

export interface MarketStackSpec {
  schema_version: string
  kind: string
  runtime_type: string
  metadata: MarketStackMetadata
  preflight?: MarketStackPreflight | null
  parameters?: MarketStackParamSpec[]
  images?: MarketStackImagesSpec | null
  steps: MarketStackStepSpec[]
}

export interface MarketStackAppliedObject {
  apiVersion: string
  kind: string
  namespace?: string
  name: string
}

export interface MarketStackStepRunView {
  id: string
  instance_id: string
  task_id?: string
  step_id: string
  step_order: number
  step_type: string
  target_namespace: string
  release_name?: string
  revision?: number
  status: 'pending' | 'running' | 'succeeded' | 'failed' | 'skipped' | string
  applied_objects: MarketStackAppliedObject[]
  log_text?: string
  error_text?: string
  started_at?: string
  finished_at?: string
  created_at: string
  updated_at: string
}

export interface MarketStackInstanceView {
  id: string
  cluster: string
  namespace: string
  instance_name: string
  app_id: string
  app_slug?: string
  display_name?: string
  chart_version_id: string
  chart_version: string
  params: Record<string, unknown>
  status: 'installing' | 'deployed' | 'upgrading' | 'rolling_back' | 'failed' | 'uninstalling' | 'uninstalled' | string
  current_step?: string
  last_task_id?: string
  last_error?: string
  created_by: string
  created_at: string
  updated_at: string
  steps: MarketStackStepRunView[]
}

export interface MarketStackPreviewReq {
  cluster: string
  namespace: string
  instance_name: string
  app_id?: string
  chart_version_id: string
  params: Record<string, unknown>
  values_overrides?: Record<string, string>
  image_overrides?: Record<string, string>
}

export interface MarketStackStepPreview {
  step_id: string
  step_order: number
  step_type: string
  enabled: boolean
  depends_on: string[]
  target_namespace: string
  release_name?: string
  chart_path?: string
  path?: string
  effective_values_yaml?: string
  rendered_manifest?: string
  manifest_diff?: string
  resolved_images: MarketResolvedImage[]
  required_rbac_resources: string[]
  warnings: string[]
}

export interface MarketStackPreviewResp {
  blocked: boolean
  preflight_checks: MarketPreflightCheck[]
  conflicts?: MarketStackConflictMatch[]
  env_hints?: MarketClusterEnvHints | null
  steps: MarketStackStepPreview[]
  warnings: string[]
  required_rbac_resources: string[]
  resolved_images: MarketResolvedImage[]
  resolved_values_notes?: string[]
}

export type MarketStackPreviewResponse = MarketStackPreviewResp

export interface MarketStackDeployReq {
  cluster: string
  namespace: string
  instance_name: string
  app_id?: string
  chart_version_id: string
  params: Record<string, unknown>
  values_overrides?: Record<string, string>
  image_overrides?: Record<string, string>
  ignore_warnings?: boolean
}

export interface MarketStackRetryReq {
  from_step_id?: string
  params?: Record<string, unknown>
  values_overrides?: Record<string, string>
  image_overrides?: Record<string, string>
}

export interface MarketStackListResp {
  items: MarketStackInstanceView[]
  total: number
}

export async function listMarketStacks(params?: {
  cluster?: string
  namespace?: string
  app_id?: string
}): Promise<MarketStackListResp> {
  const res = await rawGet<MarketStackListResp | MarketStackInstanceView[]>('/api/market/stacks', params)
  if (Array.isArray(res)) {
    const items = res.map((it) => normalizeStackInstanceView(it))
    return { items, total: items.length }
  }
  const items = Array.isArray(res?.items) ? res.items.map((it) => normalizeStackInstanceView(it)) : []
  return { items, total: typeof res?.total === 'number' ? res.total : items.length }
}

export async function getMarketStack(instanceId: string): Promise<MarketStackInstanceView> {
  const res = await rawGet<MarketStackInstanceView>(`/api/market/stacks/${encodeURIComponent(instanceId.trim())}`)
  return normalizeStackInstanceView(res)
}

export const previewMarketStack = (req: MarketStackPreviewReq) =>
  rawSend<MarketStackPreviewResp>('POST', '/api/market/stacks/preview', req)

export const installMarketStack = (req: MarketStackDeployReq) =>
  rawSend<MarketStackInstanceView>('POST', '/api/market/stacks/install', req)

export const upgradeMarketStack = (instanceId: string, req: MarketStackDeployReq) =>
  rawSend<MarketStackInstanceView>('POST', `/api/market/stacks/${encodeURIComponent(instanceId.trim())}/upgrade`, req)

export const retryMarketStack = (instanceId: string, req: MarketStackRetryReq = {}) =>
  rawSend<MarketStackInstanceView>('POST', `/api/market/stacks/${encodeURIComponent(instanceId.trim())}/retry`, req)

export interface MarketStackConflictCleanupReq {
  app_id?: string
  chart_version_id?: string
  cluster?: string
  namespace: string
  release_names: string[]
  confirm: boolean
}

export interface MarketStackConflictCleanupResp {
  cleaned?: string[]
  deleted?: string[]
  skipped?: string[]
  message?: string
}

export const cleanupMarketStackConflicts = (body: MarketStackConflictCleanupReq) =>
  rawSend<MarketStackConflictCleanupResp>('POST', '/api/market/stacks/conflicts/cleanup', body)

export const uninstallMarketStack = (instanceId: string) =>
  rawSend<{ deleted?: boolean; uninstalled?: boolean }>('DELETE', `/api/market/stacks/${encodeURIComponent(instanceId.trim())}`)
