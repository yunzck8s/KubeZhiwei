// 6.3 截断指数退避与全抖动容灾状态机 (useRateLimitBackoff) —— Open Claude UI (CDS 2.0)
// 遇 429 / 502 / 503 / 504 或网络断连错误时，按：
// delay = min(max(baseDelay, 5000) * 2^(attempt - 1) * (0.85 + Math.random() * 0.3), 600000)
// 最多自动重试 3 次；第 4 次触发熔断并调用 playSfx('disconnected')。
import { useCallback, useEffect, useRef, useState } from 'react'
import { playSfx } from '../lib/audio'

export interface BackoffState {
  retryAttempt: number
  retryingInSec: number
  circuitBroken: boolean
  /** transient=true 时跳过按错误文案判定，调用方已确知是可重试故障（如 WS 异常关闭） */
  scheduleErrorBackoff: (errMessage: string, opts?: { baseDelayMs?: number; transient?: boolean }) => void
  resetBackoff: () => void
  triggerNow: () => void
}

export function computeBackoffDelayMs(attempt: number, baseDelayMs = 5000): number {
  const effectiveBase = Math.max(baseDelayMs, 5000)
  const exp = Math.pow(2, Math.max(0, attempt - 1))
  const jitter = 0.85 + Math.random() * 0.3
  return Math.min(Math.round(effectiveBase * exp * jitter), 600_000)
}

export function isTransientError(msg: string): boolean {
  if (!msg) return false
  // 状态码按整词匹配，避免资源名里的数字（如 foo-5030）被误判为 503
  return /\b(?:429|502|503|504)\b|Failed to fetch|NetworkError|network error|timeout|ECONNREFUSED|断开|超时/i.test(
    msg,
  )
}

export function useRateLimitBackoff(
  onAutoRetry: () => void,
  maxRetries = 3,
): BackoffState {
  const [retryAttempt, setRetryAttempt] = useState(0)
  const [retryingInSec, setRetryingInSec] = useState(0)
  const [circuitBroken, setCircuitBroken] = useState(false)

  const attemptRef = useRef(0)
  const timerRef = useRef<number | null>(null)
  const retryCbRef = useRef(onAutoRetry)

  useEffect(() => {
    retryCbRef.current = onAutoRetry
  }, [onAutoRetry])

  const clearTimers = useCallback(() => {
    if (timerRef.current !== null) {
      window.clearInterval(timerRef.current)
      timerRef.current = null
    }
  }, [])

  useEffect(() => {
    return () => clearTimers()
  }, [clearTimers])

  const resetBackoff = useCallback(() => {
    clearTimers()
    attemptRef.current = 0
    setRetryAttempt(0)
    setRetryingInSec(0)
    setCircuitBroken(false)
  }, [clearTimers])

  const triggerNow = useCallback(() => {
    clearTimers()
    setRetryingInSec(0)
    setCircuitBroken(false)
    retryCbRef.current()
  }, [clearTimers])

  const scheduleErrorBackoff = useCallback(
    (errMessage: string, opts?: { baseDelayMs?: number; transient?: boolean }) => {
      const baseDelayMs = opts?.baseDelayMs ?? 5000
      clearTimers()
      if (!opts?.transient && !isTransientError(errMessage)) {
        setRetryingInSec(0)
        return
      }
      const nextAttempt = attemptRef.current + 1
      attemptRef.current = nextAttempt
      setRetryAttempt(nextAttempt)

      if (nextAttempt > maxRetries) {
        setRetryingInSec(0)
        setCircuitBroken(true)
        playSfx('disconnected')
        return
      }

      const delayMs = computeBackoffDelayMs(nextAttempt, baseDelayMs)
      const deadline = Date.now() + delayMs
      setRetryingInSec(Math.max(1, Math.ceil(delayMs / 1000)))

      timerRef.current = window.setInterval(() => {
        const remainSec = Math.ceil((deadline - Date.now()) / 1000)
        if (remainSec <= 0) {
          clearTimers()
          setRetryingInSec(0)
          retryCbRef.current()
        } else {
          setRetryingInSec(remainSec)
        }
      }, 500)
    },
    [clearTimers, maxRetries],
  )

  return {
    retryAttempt,
    retryingInSec,
    circuitBroken,
    scheduleErrorBackoff,
    resetBackoff,
    triggerNow,
  }
}
