// 6.3 通用数据拉取 Hook（集成截断指数退避与全抖动容灾状态机） —— Open Claude UI (CDS 2.0)
// 向后兼容原有 { data, loading, error } 解构，并额外返回 { retry, retryingInSec, retryAttempt, circuitBroken }。
// 支持 options.enabled（非激活 Tab 冻结请求且保留已拉取的旧数据以实现切回秒开）与渲染期同步 loading 切换（彻底消除 EmptyState -> Loading -> Table 三段闪烁）。
import { useCallback, useEffect, useState } from 'react'
import { useRateLimitBackoff } from './useRateLimitBackoff'

export interface AsyncState<T> {
  data: T | null
  loading: boolean
  error: string | null
  retry: () => void
  retryingInSec: number
  retryAttempt: number
  circuitBroken: boolean
}

export interface UseApiOptions {
  /** 是否启用当前请求（默认 true）；为 false 时不发请求且保留已缓存的 data（切回已访问 Tab 秒开并静默刷新） */
  enabled?: boolean
  /** 跨环境重置键（如 `${cluster}/${namespace}`）：变化时同步清空旧缓存 data，避免跨集群/命名空间残留 */
  resetKey?: string
}

function shallowEqualDeps(a: unknown[], b: unknown[]): boolean {
  if (a.length !== b.length) return false
  for (let i = 0; i < a.length; i++) {
    if (!Object.is(a[i], b[i])) return false
  }
  return true
}

export function useApi<T>(
  fetcher: () => Promise<T>,
  deps: unknown[],
  options?: UseApiOptions,
): AsyncState<T> {
  const enabled = options?.enabled ?? true
  const resetKey = options?.resetKey

  const [manualTick, setManualTick] = useState(0)
  const [prevResetKey, setPrevResetKey] = useState<string | undefined>(resetKey)
  const [prevDeps, setPrevDeps] = useState<unknown[]>(deps)
  const [prevEnabled, setPrevEnabled] = useState<boolean>(enabled)
  const [core, setCore] = useState<{ data: T | null; loading: boolean; error: string | null }>({
    data: null,
    loading: enabled,
    error: null,
  })

  // 渲染期同步对齐状态：避免 useEffect 滞后一帧导致切页/切 Tab 首帧出现 loading=false & data=null 的空态闪烁
  if (prevResetKey !== resetKey) {
    setPrevResetKey(resetKey)
    setPrevDeps(deps)
    setPrevEnabled(enabled)
    setCore({ data: null, loading: enabled, error: null })
  } else if (!shallowEqualDeps(prevDeps, deps) || prevEnabled !== enabled) {
    setPrevDeps(deps)
    setPrevEnabled(enabled)
    if (enabled) {
      setCore((s) => (s.loading && s.error === null ? s : { ...s, loading: true, error: null }))
    } else if (core.loading) {
      setCore((s) => ({ ...s, loading: false }))
    }
  }

  const bumpRetry = useCallback(() => {
    setManualTick((t) => t + 1)
  }, [])

  const {
    retryAttempt,
    retryingInSec,
    circuitBroken,
    scheduleErrorBackoff,
    resetBackoff,
    triggerNow,
  } = useRateLimitBackoff(bumpRetry)

  // deps / enabled / resetKey 变化即换了一个请求：清掉旧请求遗留的退避定时器与重试计数
  useEffect(() => {
    resetBackoff()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, enabled, resetKey])

  useEffect(() => {
    if (!enabled) return
    let alive = true
    // eslint-disable-next-line react-hooks/set-state-in-effect
    setCore((s) => (s.loading && s.error === null ? s : { ...s, loading: true, error: null }))
    fetcher()
      .then((data) => {
        if (!alive) return
        resetBackoff()
        setCore({ data, loading: false, error: null })
      })
      .catch((e: Error) => {
        if (!alive) return
        const msg = e?.message || '请求异常'
        setCore((s) => ({ data: s.data, loading: false, error: msg }))
        scheduleErrorBackoff(msg)
      })
    return () => {
      alive = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, enabled, resetKey, manualTick])

  return {
    data: core.data,
    loading: core.loading,
    error: core.error,
    retry: triggerNow,
    retryingInSec,
    retryAttempt,
    circuitBroken,
  }
}

