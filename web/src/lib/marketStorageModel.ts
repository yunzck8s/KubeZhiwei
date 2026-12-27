// 应用市场存储归档去重、镜像留存状态徽标与目录三分区分类/筛选纯逻辑模块。
// 相对导入严格带 .ts 后缀，供 Node 原生测试运行器直接执行。
import type { MarketAppSummary, MarketImageArtifact } from '../api/market.ts'

export interface MarketImageArchiveGroup {
  group_key: string
  tar_object_key: string
  archive_name: string
  tar_size: number
  tar_status: 'stored' | 'pinned' | 'evicted' | string
  tar_evicted_at?: string
  last_used_at?: string
  expires_at?: string
  shared_count: number
  images: MarketImageArtifact[]
}

const MS_PER_HOUR = 3_600_000
const MS_PER_DAY = 86_400_000

function pickLaterTimestamp(a?: string, b?: string): string | undefined {
  if (!a) return b
  if (!b) return a
  const ta = Date.parse(a)
  const tb = Date.parse(b)
  if (!Number.isFinite(ta)) return b
  if (!Number.isFinite(tb)) return a
  return tb > ta ? b : a
}

function mergeTarStatus(cur: string, next?: string): string {
  const a = cur.trim().toLowerCase()
  const b = (next ?? '').trim().toLowerCase()
  if (a === 'pinned' || b === 'pinned') return 'pinned'
  if (a === 'stored' || b === 'stored' || !a || !b) return 'stored'
  if (a === 'evicted' && b === 'evicted') return 'evicted'
  return b || a || 'stored'
}

function archiveBasename(tarObjectKey: string, fallbackArt: MarketImageArtifact): string {
  const clean = tarObjectKey.trim()
  if (clean) {
    const parts = clean.split('/')
    return parts[parts.length - 1] || clean
  }
  if (fallbackArt.image_name && fallbackArt.image_tag) {
    return `${fallbackArt.image_name}:${fallbackArt.image_tag}`
  }
  return fallbackArt.source_image || fallbackArt.image_name || fallbackArt.id
}

/**
 * 按 tar_object_key 对镜像制品做去重归档分组，避免多镜像共包（如 vm-stack-amd64.tar）
 * 在前端展示和容量统计时被重复计算 N 次 tar_size。
 */
export function groupImageArtifactsByArchive(
  images: MarketImageArtifact[] | null | undefined,
): MarketImageArchiveGroup[] {
  if (!Array.isArray(images) || images.length === 0) return []
  const groups = new Map<string, MarketImageArchiveGroup>()

  for (let idx = 0; idx < images.length; idx++) {
    const art = images[idx]
    const tarKey = (art.tar_object_key ?? '').trim()
    const groupKey = tarKey ? `tar:${tarKey}` : `img:${art.id || `${art.image_name}:${art.image_tag}:${idx}`}`
    const candidateSize =
      typeof art.tar_size === 'number' && art.tar_size > 0
        ? art.tar_size
        : !tarKey && typeof art.size === 'number' && art.size > 0
          ? art.size
          : 0
    const normalizedStatus = (art.tar_status ?? '').trim().toLowerCase() || 'stored'
    const existing = groups.get(groupKey)
    if (!existing) {
      groups.set(groupKey, {
        group_key: groupKey,
        tar_object_key: tarKey,
        archive_name: archiveBasename(tarKey, art),
        tar_size: candidateSize,
        tar_status: normalizedStatus,
        tar_evicted_at: art.tar_evicted_at,
        last_used_at: art.last_used_at,
        expires_at: art.expires_at,
        shared_count: Math.max(1, art.shared_count ?? 1),
        images: [art],
      })
      continue
    }
    existing.images.push(art)
    existing.tar_size = Math.max(existing.tar_size, candidateSize)
    existing.tar_status = mergeTarStatus(existing.tar_status, normalizedStatus)
    existing.tar_evicted_at = pickLaterTimestamp(existing.tar_evicted_at, art.tar_evicted_at)
    existing.last_used_at = pickLaterTimestamp(existing.last_used_at, art.last_used_at)
    existing.expires_at = pickLaterTimestamp(existing.expires_at, art.expires_at)
    existing.shared_count = Math.max(existing.shared_count, existing.images.length, art.shared_count ?? 0)
  }

  return Array.from(groups.values())
}

/** 汇总未淘汰镜像归档的去重实际占用字节数。 */
export function sumDeduplicatedArchiveBytes(groups: MarketImageArchiveGroup[]): number {
  let total = 0
  for (const g of groups) {
    if ((g.tar_status ?? '').trim().toLowerCase() === 'evicted') continue
    total += Math.max(0, g.tar_size)
  }
  return total
}

export type ImageRetentionDotKind = 'ready' | 'warning' | 'info' | 'muted'

export interface ImageRetentionBadge {
  dotKind: ImageRetentionDotKind
  label: string
  tooltip: string
}

/**
 * 计算镜像归档的留存状态徽标与悬停说明：
 * - evicted -> muted（已淘汰，可跨仓同步或补传恢复）
 * - pinned -> info（永久固定）
 * - retentionDays <= 0 -> ready（永久留存）
 * - 剩余 < 24h -> warning（即将过期告警）
 * - 剩余 >= 24h -> ready（剩余 N 天）
 */
export function formatImageRetentionBadge(
  art: Pick<MarketImageArtifact, 'tar_status' | 'tar_evicted_at' | 'last_used_at' | 'expires_at'>,
  retentionDays: number,
  nowMs: number = Date.now(),
): ImageRetentionBadge {
  const status = (art.tar_status ?? '').trim().toLowerCase()
  if (status === 'evicted') {
    const evictedAt = art.tar_evicted_at ? `（淘汰时间：${art.tar_evicted_at}）` : ''
    return {
      dotKind: 'muted',
      label: '已淘汰',
      tooltip: `tar 归档已按留存策略从对象存储清理${evictedAt}，仍可通过集群仓库接力同步或补传离线包恢复。`,
    }
  }
  if (status === 'pinned') {
    return {
      dotKind: 'info',
      label: '永久固定',
      tooltip: '已手动 Pin 固定，自动存储 GC 不会淘汰此镜像归档。',
    }
  }
  if (retentionDays <= 0) {
    return {
      dotKind: 'ready',
      label: '永久留存',
      tooltip: '当前系统留存策略为永久保留（retentionDays=0），不会自动淘汰。',
    }
  }

  let expiresMs = art.expires_at ? Date.parse(art.expires_at) : Number.NaN
  if (!Number.isFinite(expiresMs) && art.last_used_at) {
    const lastUsedMs = Date.parse(art.last_used_at)
    if (Number.isFinite(lastUsedMs)) {
      expiresMs = lastUsedMs + retentionDays * MS_PER_DAY
    }
  }

  if (!Number.isFinite(expiresMs)) {
    return {
      dotKind: 'ready',
      label: `${retentionDays} 天留存`,
      tooltip: `按当前策略留存 ${retentionDays} 天，每次部署或同步会自动续期。`,
    }
  }

  const remainingMs = expiresMs - nowMs
  if (remainingMs <= 0) {
    return {
      dotKind: 'warning',
      label: '即将清理',
      tooltip: '已超过留存期限，将在下次存储 GC 周期内淘汰（未淘汰前仍可 Pin 固定或部署续期）。',
    }
  }
  if (remainingMs < MS_PER_DAY) {
    const hoursLeft = Math.max(1, Math.ceil(remainingMs / MS_PER_HOUR))
    return {
      dotKind: 'warning',
      label: `剩余 ${hoursLeft} 小时`,
      tooltip: `距自动清理不足 24 小时（约 ${hoursLeft} 小时后过期），重新部署、同步或 Pin 固定可延长留存。`,
    }
  }

  const daysLeft = Math.max(1, Math.floor(remainingMs / MS_PER_DAY))
  return {
    dotKind: 'ready',
    label: `剩余 ${daysLeft} 天`,
    tooltip: `距自动清理剩余约 ${daysLeft} 天（按 ${retentionDays} 天滑动留存策略，使用或同步时自动续期）。`,
  }
}

export type MarketCatalogTab = 'deployable' | 'support_asset'

export function isStackAppSummary(
  app?: Pick<MarketAppSummary, 'app_type' | 'package_kind'> | null,
): boolean {
  if (!app) return false
  return (
    (app.app_type ?? '').trim().toLowerCase() === 'stack' ||
    (app.package_kind ?? '').trim().toLowerCase() === 'stack'
  )
}

export function classifyMarketCatalogTab(
  app?: Pick<MarketAppSummary, 'app_type' | 'runtime_type' | 'package_kind'> | null,
): MarketCatalogTab {
  if (!app) return 'deployable'
  const rt = (app.runtime_type ?? '').trim().toLowerCase()
  const at = (app.app_type ?? '').trim().toLowerCase()
  const pk = (app.package_kind ?? '').trim().toLowerCase()
  if (rt === 'tool_image' || at === 'tool_image' || pk === 'tool_image' || at === 'image') {
    return 'support_asset'
  }
  return 'deployable'
}

export interface MarketCatalogFilterOptions {
  keyword?: string
  category?: string
  runtimeType?: string
}

function matchesKeyword(app: MarketAppSummary, keyword?: string): boolean {
  const q = (keyword ?? '').trim().toLowerCase()
  if (!q) return true
  const hay = [
    app.id,
    app.app_id ?? '',
    app.slug ?? '',
    app.name ?? '',
    app.display_name,
    app.description ?? '',
    app.category ?? '',
    ...(app.labels ?? []),
  ]
    .join(' ')
    .toLowerCase()
  return hay.includes(q)
}

function normalizedRuntimeBucket(app: MarketAppSummary): 'k8s' | 'binary' | 'tool_image' {
  const rt = (app.runtime_type ?? '').trim().toLowerCase()
  if (rt === 'binary') return 'binary'
  if (rt === 'tool_image') return 'tool_image'
  return 'k8s'
}

export function filterDeployableMarketApps(
  apps: MarketAppSummary[],
  opts: MarketCatalogFilterOptions = {},
): MarketAppSummary[] {
  const category = (opts.category ?? '').trim()
  const runtimeType = (opts.runtimeType ?? '').trim().toLowerCase()
  return apps.filter((app) => {
    if (classifyMarketCatalogTab(app) !== 'deployable') return false
    if (category && app.category !== category) return false
    if (runtimeType) {
      if (runtimeType === 'stack') {
        if (!isStackAppSummary(app)) return false
      } else if (normalizedRuntimeBucket(app) !== runtimeType) {
        return false
      }
    }
    return matchesKeyword(app, opts.keyword)
  })
}

export function filterSupportAssetApps(
  apps: MarketAppSummary[],
  opts: Pick<MarketCatalogFilterOptions, 'keyword' | 'category'> = {},
): MarketAppSummary[] {
  const category = (opts.category ?? '').trim()
  return apps.filter((app) => {
    if (classifyMarketCatalogTab(app) !== 'support_asset') return false
    if (category && app.category !== category) return false
    return matchesKeyword(app, opts.keyword)
  })
}
