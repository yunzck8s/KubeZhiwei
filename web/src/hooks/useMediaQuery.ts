import { useCallback, useSyncExternalStore } from 'react'

function mediaQueryMatches(query: string): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia(query).matches
}

function getServerSnapshot(): boolean {
  return false
}

/** 订阅 matchMedia。query 不变时 subscribe / getSnapshot 保持稳定。 */
export function useMediaQuery(query: string): boolean {
  const subscribe = useCallback((onStoreChange: () => void) => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return () => {}
    const mql = window.matchMedia(query)
    mql.addEventListener('change', onStoreChange)
    return () => mql.removeEventListener('change', onStoreChange)
  }, [query])

  const getSnapshot = useCallback(() => mediaQueryMatches(query), [query])

  return useSyncExternalStore(subscribe, getSnapshot, getServerSnapshot)
}
