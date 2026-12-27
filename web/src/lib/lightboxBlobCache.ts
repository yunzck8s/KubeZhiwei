// 纯 TypeScript 灯箱幻灯片懒加载与 Blob URL 会话级缓存（零 React/DOM 依赖，可直接由 `node --test` 执行）。
// 仅对当前可见窗口（默认前后 2 帧）按需触发 loadSrc()，同一会话内命中缓存不重拉，
// 并发请求去重，并在 dispose() 关闭或卸载时统一 revoke 所有由缓存创建的 Blob URL。

export interface LightboxCacheItem {
  src?: string
  loadSrc?: () => Promise<string>
}

export interface SlideLoadState {
  src?: string
  loading: boolean
  error?: string
}

export interface LightboxBlobCacheOptions {
  revokeObjectUrl?: (url: string) => void
  windowRadius?: number
}

export interface LightboxBlobCache {
  activate: () => void
  syncWindow: (currentIndex: number) => Promise<void>
  ensureLoaded: (index: number) => Promise<string | undefined>
  retry: (index: number) => Promise<string | undefined>
  getSlideState: (index: number) => SlideLoadState
  getResolvedUrls: () => ReadonlyMap<number, string>
  subscribe: (listener: () => void) => () => void
  getVersion: () => number
  isDisposed: () => boolean
  dispose: () => void
}

export function getLightboxWindowIndices(currentIndex: number, total: number, radius = 2): number[] {
  if (total <= 0) return []
  const center = Math.max(0, Math.min(total - 1, currentIndex))
  const out: number[] = []
  for (let i = 0; i < total; i++) {
    if (Math.abs(i - center) <= radius) out.push(i)
  }
  return out
}

function defaultRevokeObjectUrl(url: string): void {
  if (url.startsWith('blob:') && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    URL.revokeObjectURL(url)
  }
}

export function createLightboxBlobCache(
  items: readonly LightboxCacheItem[],
  options?: LightboxBlobCacheOptions,
): LightboxBlobCache {
  const windowRadius = options?.windowRadius ?? 2
  const revokeUrl = options?.revokeObjectUrl ?? defaultRevokeObjectUrl

  const resolvedUrls = new Map<number, string>()
  const inFlight = new Map<number, Promise<string | undefined>>()
  const errors = new Map<number, string>()
  const listeners = new Set<() => void>()

  let active = true
  let generation = 1
  let version = 0

  const bump = () => {
    version += 1
    for (const listener of Array.from(listeners)) {
      listener()
    }
  }

  const ensureLoaded = (index: number): Promise<string | undefined> => {
    if (!active || index < 0 || index >= items.length) {
      return Promise.resolve(undefined)
    }
    const item = items[index]
    if (item.src) {
      return Promise.resolve(item.src)
    }
    const cached = resolvedUrls.get(index)
    if (cached) {
      return Promise.resolve(cached)
    }
    const pending = inFlight.get(index)
    if (pending) {
      return pending
    }
    if (errors.has(index) || !item.loadSrc) {
      return Promise.resolve(undefined)
    }

    const gen = generation
    const load = item.loadSrc
    let rawPromise: Promise<string>
    try {
      rawPromise = Promise.resolve(load())
    } catch (err) {
      rawPromise = Promise.reject(err)
    }
    const promise = rawPromise
      .then((url) => {
        inFlight.delete(index)
        if (!active || gen !== generation) {
          if (url) revokeUrl(url)
          return undefined
        }
        if (url) {
          resolvedUrls.set(index, url)
        } else {
          errors.set(index, '未能获取图片地址')
        }
        bump()
        return url || undefined
      })
      .catch((err: unknown) => {
        inFlight.delete(index)
        if (!active || gen !== generation) {
          return undefined
        }
        const msg = err instanceof Error ? err.message : String(err || '加载图片失败')
        errors.set(index, msg)
        bump()
        return undefined
      })

    inFlight.set(index, promise)
    bump()
    return promise
  }

  const syncWindow = async (currentIndex: number): Promise<void> => {
    if (!active) return
    const indices = getLightboxWindowIndices(currentIndex, items.length, windowRadius)
    await Promise.all(indices.map((idx) => ensureLoaded(idx)))
  }

  const retry = (index: number): Promise<string | undefined> => {
    if (!active) return Promise.resolve(undefined)
    errors.delete(index)
    return ensureLoaded(index)
  }

  const getSlideState = (index: number): SlideLoadState => {
    const item = items[index]
    if (!item) return { loading: false }
    if (item.src) return { src: item.src, loading: false }
    const cached = resolvedUrls.get(index)
    if (cached) return { src: cached, loading: false }
    const err = errors.get(index)
    if (err) return { loading: false, error: err }
    if (inFlight.has(index)) return { loading: true }
    return { loading: Boolean(item.loadSrc) }
  }

  const dispose = () => {
    if (!active && resolvedUrls.size === 0 && inFlight.size === 0 && errors.size === 0) {
      return
    }
    active = false
    generation += 1
    for (const url of resolvedUrls.values()) {
      revokeUrl(url)
    }
    resolvedUrls.clear()
    inFlight.clear()
    errors.clear()
    bump()
  }

  const activate = () => {
    if (active) return
    active = true
    generation += 1
    bump()
  }

  const subscribe = (listener: () => void) => {
    listeners.add(listener)
    return () => {
      listeners.delete(listener)
    }
  }

  return {
    activate,
    syncWindow,
    ensureLoaded,
    retry,
    getSlideState,
    getResolvedUrls: () => resolvedUrls,
    subscribe,
    getVersion: () => version,
    isDisposed: () => !active,
    dispose,
  }
}
