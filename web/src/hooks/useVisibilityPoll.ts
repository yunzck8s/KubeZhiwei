import { useEffect, useRef } from 'react'

export interface VisibilityPollEnv {
  now: () => number
  isHidden: () => boolean
  setTimer: (cb: () => void, ms: number) => unknown
  clearTimer: (id: unknown) => void
  setTimeoutFn: (cb: () => void, ms: number) => unknown
  clearTimeoutFn: (id: unknown) => void
  subscribeVisibility: (listener: () => void) => () => void
}

export interface StartVisibilityPollOptions {
  intervalMs: number
  onTick: () => unknown
  /** true 时退化为单次延迟触发（若到期时标签页隐藏，则延后至恢复可见时立即补发一次） */
  once?: boolean
  env?: Partial<VisibilityPollEnv>
}

export interface UseVisibilityPollOptions {
  /** 是否启用轮询（默认 true）；为 false 时不注册定时器与事件监听 */
  enabled?: boolean
}

const DEFAULT_ENV: VisibilityPollEnv = {
  now: () => Date.now(),
  isHidden: () => (typeof document !== 'undefined' ? Boolean(document.hidden) : false),
  setTimer: (cb, ms) => globalThis.setInterval(cb, ms),
  clearTimer: (id) => globalThis.clearInterval(id as ReturnType<typeof setInterval>),
  setTimeoutFn: (cb, ms) => globalThis.setTimeout(cb, ms),
  clearTimeoutFn: (id) => globalThis.clearTimeout(id as ReturnType<typeof setTimeout>),
  subscribeVisibility: (listener) => {
    if (typeof document === 'undefined') return () => {}
    document.addEventListener('visibilitychange', listener)
    return () => document.removeEventListener('visibilitychange', listener)
  },
}

/** 判断标签页恢复可见时是否已超过一个轮询周期，需要立即补拉。 */
export function shouldCatchUpOnVisible(
  hidden: boolean,
  nowMs: number,
  lastRunAtMs: number,
  intervalMs: number,
): boolean {
  return !hidden && Number.isFinite(intervalMs) && intervalMs > 0 && nowMs - lastRunAtMs >= intervalMs
}

/**
 * 启动带页面可见性守卫的定时轮询（或单次延迟调度）：
 * - `document.hidden` 为 true 时跳过触发，避免后台标签页空耗后端；
 * - 切回前台触发 `visibilitychange` 且距上次执行已超过 `intervalMs` 时立即补拉一次，并重排间隔定时器。
 */
export function startVisibilityPoll(options: StartVisibilityPollOptions): () => void {
  const { intervalMs, onTick, once = false } = options
  if (!Number.isFinite(intervalMs) || intervalMs <= 0) return () => {}

  const env: VisibilityPollEnv = options.env ? { ...DEFAULT_ENV, ...options.env } : DEFAULT_ENV
  let lastRunAt = env.now()
  let disposed = false
  let inFlight = false
  let timerId: unknown = null
  let unsubVisibility: (() => void) | null = null

  const clearScheduled = () => {
    if (timerId === null) return
    if (once) env.clearTimeoutFn(timerId)
    else env.clearTimer(timerId)
    timerId = null
  }

  const cleanup = () => {
    if (disposed) return
    disposed = true
    clearScheduled()
    unsubVisibility?.()
    unsubVisibility = null
  }

  const fire = () => {
    if (disposed || inFlight) return
    lastRunAt = env.now()
    if (once) cleanup()
    const result = onTick()
    if (result !== null && (typeof result === 'object' || typeof result === 'function') && typeof (result as PromiseLike<unknown>).then === 'function') {
      inFlight = true
      const finish = () => {
        inFlight = false
      }
      void Promise.resolve(result).then(finish, finish)
    }
  }

  const onTimer = () => {
    if (disposed || inFlight || env.isHidden()) return
    fire()
  }

  const armTimer = () => {
    if (disposed) return
    clearScheduled()
    timerId = once ? env.setTimeoutFn(onTimer, intervalMs) : env.setTimer(onTimer, intervalMs)
  }

  const onVisibilityChange = () => {
    if (disposed || inFlight) return
    if (!shouldCatchUpOnVisible(env.isHidden(), env.now(), lastRunAt, intervalMs)) return
    fire()
    if (!once && !disposed) armTimer()
  }

  armTimer()
  unsubVisibility = env.subscribeVisibility(onVisibilityChange)
  return cleanup
}

/** React Hook：在标签页可见时按 `intervalMs` 轮询，隐藏时挂起，恢复可见且超期时立即补拉。 */
export function useVisibilityPoll(
  onTick: () => unknown,
  intervalMs: number,
  options?: UseVisibilityPollOptions,
): void {
  const enabled = options?.enabled ?? true
  const onTickRef = useRef(onTick)

  useEffect(() => {
    onTickRef.current = onTick
  }, [onTick])

  useEffect(() => {
    if (!enabled || !Number.isFinite(intervalMs) || intervalMs <= 0) return
    return startVisibilityPoll({
      intervalMs,
      onTick: () => onTickRef.current(),
    })
  }, [enabled, intervalMs])
}
