import { useCallback, useEffect, useState } from 'react'
import { publishSyncEvent, useSyncChannel, type CrdFavoriteBroadcastItem } from './broadcast'
import { resolveCrdSummaryBrand } from './crdBrand'

const STORAGE_KEY = 'kubea.crd.favorites.v1'
const LOCAL_EVENT_NAME = 'kubea:crd-favs'

export type CrdFavoriteItem = CrdFavoriteBroadcastItem

export function toCrdFavoriteItem(crd: {
  name: string
  kind: string
  plural: string
  group: string
  scope: 'Namespaced' | 'Cluster'
  categories?: string[]
  brand_key?: string
  ecosystem?: string
}): CrdFavoriteItem {
  const brand = resolveCrdSummaryBrand(crd)
  return {
    name: crd.name,
    kind: crd.kind,
    plural: crd.plural,
    group: crd.group,
    scope: crd.scope,
    brandKey: brand.brandKey,
    ecosystem: brand.ecosystem,
  }
}

function sanitizeFavorites(raw: unknown): CrdFavoriteItem[] {
  if (!Array.isArray(raw)) return []
  const seen = new Set<string>()
  const out: CrdFavoriteItem[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue
    const rec = item as Partial<CrdFavoriteItem>
    const name = typeof rec.name === 'string' ? rec.name.trim() : ''
    if (!name || seen.has(name)) continue
    seen.add(name)
    out.push({
      name,
      kind: typeof rec.kind === 'string' && rec.kind ? rec.kind : name,
      plural: typeof rec.plural === 'string' ? rec.plural : '',
      group: typeof rec.group === 'string' ? rec.group : '',
      scope: rec.scope === 'Cluster' ? 'Cluster' : 'Namespaced',
      brandKey: typeof rec.brandKey === 'string' ? rec.brandKey : undefined,
      ecosystem: typeof rec.ecosystem === 'string' ? rec.ecosystem : undefined,
    })
  }
  return out
}

export function loadCrdFavorites(): CrdFavoriteItem[] {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return []
    return sanitizeFavorites(JSON.parse(raw))
  } catch {
    return []
  }
}

export function isCrdFavorite(crdName: string, favs?: CrdFavoriteItem[]): boolean {
  const list = favs ?? loadCrdFavorites()
  return list.some((it) => it.name === crdName)
}

function saveFavorites(next: CrdFavoriteItem[]) {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(next))
  } catch {
    // 隐私模式或存储配额不足时保留内存态
  }
  try {
    window.dispatchEvent(new CustomEvent(LOCAL_EVENT_NAME, { detail: next }))
  } catch {
    // 非浏览器测试环境跳过
  }
  publishSyncEvent({ type: 'crd_favs_changed', favs: next })
}

export function toggleCrdFavorite(item: CrdFavoriteItem): CrdFavoriteItem[] {
  const current = loadCrdFavorites()
  const exists = current.some((it) => it.name === item.name)
  const next = exists
    ? current.filter((it) => it.name !== item.name)
    : [...current, ...sanitizeFavorites([item])]
  saveFavorites(next)
  return next
}

/**
 * 订阅自定义资源（CRD）收藏列表：同标签页实时联动 Sidebar，并跨标签页通过 BroadcastChannel 同步。
 */
export function useCrdFavorites() {
  const [favorites, setFavorites] = useState<CrdFavoriteItem[]>(() => loadCrdFavorites())

  useEffect(() => {
    const onLocal = (ev: Event) => {
      const detail = (ev as CustomEvent<CrdFavoriteItem[] | undefined>).detail
      setFavorites(detail ? sanitizeFavorites(detail) : loadCrdFavorites())
    }
    const onStorage = (ev: StorageEvent) => {
      if (ev.key === STORAGE_KEY) setFavorites(loadCrdFavorites())
    }
    window.addEventListener(LOCAL_EVENT_NAME, onLocal)
    window.addEventListener('storage', onStorage)
    return () => {
      window.removeEventListener(LOCAL_EVENT_NAME, onLocal)
      window.removeEventListener('storage', onStorage)
    }
  }, [])

  useSyncChannel((msg) => {
    if (msg.type === 'crd_favs_changed') {
      setFavorites(sanitizeFavorites(msg.favs))
    }
  })

  const isFavorite = useCallback(
    (crdName: string) => favorites.some((it) => it.name === crdName),
    [favorites],
  )

  const toggleFavorite = useCallback((item: CrdFavoriteItem) => {
    const next = toggleCrdFavorite(item)
    setFavorites(next)
    return next
  }, [])

  return { favorites, isFavorite, toggleFavorite }
}
