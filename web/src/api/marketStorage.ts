// 应用市场对象存储留存策略、GC 清理、镜像 Pin 与 Chart 单版本删除 API 客户端。
import { rawGet, rawSend } from './client'

export interface MarketStorageSettings {
  image_retention_days: number
  raw_bundle_retention_hours: number
  gc_interval_hours: number
  quota_warn_gib: number
  retention_clock_mode?: 'last_used_at' | 'created_at' | string
  protect_unsynced_images: boolean
  protect_tool_images: boolean
  raw_bundle_cleanup_mode?: 'after_parse' | 'ttl_hours' | string
  auto_cleanup_raw_bundles: boolean
  updated_at?: string
  updated_by?: string
}

export interface MarketStorageBreakdown {
  image_archives_bytes: number
  image_archive_count: number
  pinned_archives_bytes?: number
  pinned_archive_count?: number
  evicted_image_count?: number
  charts_bytes: number
  chart_count?: number
  stack_bytes?: number
  raw_bundles_bytes: number
  raw_bundle_count?: number
  pending_raw_cleanup_bytes?: number
  staging_bytes?: number
  total_bytes: number
}

export interface MarketStorageGCRecord {
  run_at: string
  started_at?: string
  finished_at?: string
  dry_run: boolean
  triggered_by?: string
  operator?: string
  evicted_archives: number
  evicted_images?: number
  cleaned_raw_bundles: number
  cleaned_orphan_objects?: number
  cleaned_staging_objects?: number
  freed_bytes: number
  skipped_locked?: number
  skipped_unsynced?: number
  errors?: string[]
}

export interface MarketStorageOverview {
  settings: MarketStorageSettings
  bucket?: string
  total_bytes?: number
  image_bytes?: number
  chart_bytes?: number
  stack_bytes?: number
  raw_bundle_bytes?: number
  staging_bytes?: number
  image_archive_count?: number
  evicted_archive_count?: number
  pinned_archive_count?: number
  reclaimable_bytes?: number
  reclaimable_archives?: number
  breakdown: MarketStorageBreakdown
  quota_warn_bytes?: number
  usage_ratio?: number
  over_warn_quota?: boolean
  last_gc?: MarketStorageGCRecord | null
  recent_gc_runs?: MarketStorageGCRecord[]
}

export interface MarketStorageGCCandidate {
  kind: 'image_archive' | 'raw_bundle' | 'staging_part' | string
  object_key: string
  app_id?: string
  display_name?: string
  image_names?: string[]
  size_bytes: number
  expires_at?: string
  last_used_at?: string
  reason?: string
  skipped_reason?: string
}

export interface MarketStorageGCResult {
  dry_run: boolean
  run_at?: string
  started_at?: string
  finished_at?: string
  evicted_archives: number
  evicted_images: number
  cleaned_raw_bundles: number
  cleaned_orphan_objects?: number
  cleaned_staging_objects?: number
  freed_bytes: number
  skipped_locked?: number
  skipped_unsynced?: number
  candidates?: MarketStorageGCCandidate[]
  skipped?: MarketStorageGCCandidate[]
  errors?: string[]
  overview?: MarketStorageOverview
}

export interface MarketImagePinResp {
  image_id?: string
  tar_object_key?: string
  tar_status: 'stored' | 'pinned' | 'evicted' | string
  updated_count?: number
}

export interface DeleteMarketChartVersionResp {
  deleted: boolean
  deleted_images?: number
  deleted_s3_objects?: number
}

export const getMarketStorageSettings = () =>
  rawGet<MarketStorageOverview>('/api/market/settings/storage')

export const updateMarketStorageSettings = (body: Partial<MarketStorageSettings>) =>
  rawSend<MarketStorageOverview>('PUT', '/api/market/settings/storage', body)

export const runMarketStorageCleanup = (
  body: { dry_run?: boolean; include_unsynced?: boolean } = {},
) => rawSend<MarketStorageGCResult>('POST', '/api/market/settings/storage/cleanup', body)

export const setMarketImagePin = (imageId: string, pinned: boolean) =>
  rawSend<MarketImagePinResp>(
    'PUT',
    `/api/market/images/${encodeURIComponent(imageId.trim())}/pin`,
    { pinned },
  )

export const deleteMarketChartVersion = (appId: string, version: string, variant?: string) =>
  rawSend<DeleteMarketChartVersionResp>(
    'DELETE',
    `/api/market/apps/${encodeURIComponent(appId.trim())}/charts/${encodeURIComponent(version.trim())}`,
    undefined,
    { variant: variant?.trim() || undefined },
  )
