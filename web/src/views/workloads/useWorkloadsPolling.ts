// 工作负载列表的局部静默双档刷新：写操作或过渡态 2s 快档，稳态 10s 低频同步，不触发全局 refresh()（来自原 Workloads.tsx，无 antd）。
import { useCallback, useEffect, useRef, useState } from 'react'
import type { TabKey } from './workloadsListModel'

export function useWorkloadsPolling(tab: TabKey) {
  const [localTick, setLocalTick] = useState(0)
  const [metricsTick, setMetricsTick] = useState(0)
  const [manualSpinTick, setManualSpinTick] = useState(-1)
  const watchUntilRef = useRef(0)
  const fastSinceRef = useRef(0)
  const lastPollAtRef = useRef(0)
  const lastMetricsAtRef = useRef(0)

  const bumpLocal = useCallback((fastWindowMs = 15_000, isManual = false) => {
    const now = Date.now()
    if (fastWindowMs > 0) {
      watchUntilRef.current = Math.max(watchUntilRef.current, now + fastWindowMs)
      fastSinceRef.current = now
    }
    lastPollAtRef.current = now
    lastMetricsAtRef.current = now
    setLocalTick((t) => {
      const next = t + 1
      if (isManual) setManualSpinTick(next)
      return next
    })
    setMetricsTick((t) => t + 1)
  }, [])

  // 页面按当前数据里是否有过渡态行回写；ref 避免定时器闭包读到旧值
  const hasTransitionRef = useRef(false)
  const setTransitioning = useCallback((v: boolean) => {
    hasTransitionRef.current = v
  }, [])

  const tabRef = useRef(tab)
  useEffect(() => {
    tabRef.current = tab
  }, [tab])

  useEffect(() => {
    lastPollAtRef.current = Date.now()
    lastMetricsAtRef.current = Date.now()
    const timer = window.setInterval(() => {
      if (document.hidden) return
      const now = Date.now()
      const inWatch = now < watchUntilRef.current
      if (hasTransitionRef.current) {
        if (fastSinceRef.current === 0) fastSinceRef.current = now
      } else if (!inWatch) {
        fastSinceRef.current = 0
      }
      const withinFastCap = fastSinceRef.current > 0 && now - fastSinceRef.current < 180_000
      const wantFast = inWatch || (hasTransitionRef.current && withinFastCap)
      const curTab = tabRef.current
      const intervalMs = wantFast ? 2_000 : curTab === 'cronjobs' ? 30_000 : 10_000
      if (now - lastPollAtRef.current >= intervalMs) {
        lastPollAtRef.current = now
        setLocalTick((t) => t + 1)
      }
      if (curTab === 'pods' && now - lastMetricsAtRef.current >= 10_000) {
        lastMetricsAtRef.current = now
        setMetricsTick((t) => t + 1)
      }
    }, 2_000)

    const onVisibility = () => {
      if (!document.hidden && Date.now() - lastPollAtRef.current >= 10_000) {
        lastPollAtRef.current = Date.now()
        setLocalTick((t) => t + 1)
      }
    }
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [])

  return { localTick, metricsTick, manualSpinTick, bumpLocal, setTransitioning }
}
