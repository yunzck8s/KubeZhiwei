import { useLayoutEffect, useRef } from 'react'
import { queryGrafanaPanel, type GrafanaPanelQueryResult } from '../../api/grafana'
import { createManualRefreshTracker, type GrafanaManualPanelWork, type ManualRefreshTracker } from '../../lib/manualRefresh'
import type { ConcurrencyPool } from './grafanaModel'

export function useGrafanaPanelRequest({
  eligible, varsReady, cluster, dashboardUid, panelId, startSec, endSec, stepSec, vars,
  varsJsonKey, refreshTick, manualGen, manualPanelWork, queryPool, setResult, setError, setLoading,
}: {
  eligible: boolean
  varsReady: boolean
  cluster: string
  dashboardUid: string
  panelId: number
  startSec: number
  endSec: number
  stepSec: number
  vars: Record<string, string[]>
  varsJsonKey: string
  refreshTick: number
  manualGen: number
  manualPanelWork: GrafanaManualPanelWork
  queryPool: ConcurrencyPool
  setResult: (result: GrafanaPanelQueryResult) => void
  setError: (error: string | null) => void
  setLoading: (loading: boolean) => void
}) {
  const refreshTrackerRef = useRef<ManualRefreshTracker | null>(null)

  // 面板就绪提交时登记队列工作，避免定时器抢在普通 effect 前刷新。
  useLayoutEffect(() => {
    const tracker = refreshTrackerRef.current ?? (refreshTrackerRef.current = createManualRefreshTracker(manualGen))
    if (!eligible) {
      tracker.acknowledge(manualGen)
      return
    }
    if (!varsReady) return
    const abortCtrl = new AbortController()
    const isManualRefresh = manualGen > tracker.acknowledgedGen
    const releaseManualWork = isManualRefresh ? manualPanelWork.begin(manualGen) : undefined
    queryPool
      .run(() => {
        return queryGrafanaPanel({
          cluster, uid: dashboardUid, panelId,
          start: startSec, end: endSec, step: stepSec, vars,
          nocache: isManualRefresh || undefined,
        })
      }, abortCtrl.signal)
      .then((res) => {
        if (abortCtrl.signal.aborted) return
        tracker.acknowledge(manualGen)
        setResult(res)
        setError(null)
        setLoading(false)
      })
      .catch((err: unknown) => {
        if (abortCtrl.signal.aborted) return
        if (err instanceof DOMException && err.name === 'AbortError') return
        tracker.acknowledge(manualGen)
        setError(err instanceof Error ? err.message : String(err))
        setLoading(false)
      })
      .finally(() => releaseManualWork?.())
    return () => {
      abortCtrl.abort()
      releaseManualWork?.()
    }
    // varsJsonKey 已完整表达 vars 内容变更
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [eligible, varsReady, cluster, dashboardUid, panelId, startSec, endSec, stepSec, varsJsonKey, refreshTick, manualGen, manualPanelWork, queryPool, setResult, setError, setLoading])
}
