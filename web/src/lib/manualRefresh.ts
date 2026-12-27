/**
 * 手动刷新（nocache=1）代次追踪器。
 *
 * 将「显式手动刷新」与「初始挂载 / 筛选变更 / 定时器 autoTick / Tab 切入补拉 / retry 重试」彻底隔离：
 * - 即使进入页面前全局 refreshToken 已 > 0，页面内的 manualGen 仍从 0 起算；
 * - 仅当 manualGen > acknowledgedGen 时，在当前提交周期内首次消费对应端点 key 返回 true；
 * - 同一提交周期末尾调用 acknowledge(manualGen)，使未启用（enabled: false）的端点在后续切 Tab 启用时不会误发陈旧的 nocache=1；
 * - 后续 autoTick、筛选变更或退避 retry 时 manualGen 不变，均返回 false。
 */
export interface ManualRefreshTracker {
  consume: (key: string, manualGen: number) => boolean
  acknowledge: (manualGen: number) => void
  reset: () => void
  readonly acknowledgedGen: number
}

export function createManualRefreshTracker(initialGen = 0): ManualRefreshTracker {
  let acknowledged = initialGen
  const consumedByKey = new Map<string, number>()

  return {
    get acknowledgedGen() {
      return acknowledged
    },
    consume(key: string, manualGen: number): boolean {
      if (manualGen <= acknowledged) return false
      const prev = consumedByKey.get(key) ?? initialGen
      if (manualGen <= prev) return false
      consumedByKey.set(key, manualGen)
      return true
    },
    acknowledge(manualGen: number): void {
      if (manualGen > acknowledged) {
        acknowledged = manualGen
      }
    },
    reset(): void {
      acknowledged = initialGen
      consumedByKey.clear()
    },
  }
}

/**
 * 仅在 shouldNoCache 为 true 时返回 `{ nocache: true }`，否则返回 undefined。
 */
export function toNoCacheOption(shouldNoCache: boolean): { nocache: true } | undefined {
  return shouldNoCache ? { nocache: true } : undefined
}

/**
 * 单端点懒初始化 + 一次性消费并立即确认（供子组件如 GrafanaPanelCard 使用）。
 */
export function consumeOneShotNoCache(
  box: { current: ManualRefreshTracker | null },
  key: string,
  manualGen: number,
): boolean {
  if (!box.current) {
    box.current = createManualRefreshTracker(manualGen)
  }
  const hit = box.current.consume(key, manualGen)
  box.current.acknowledge(manualGen)
  return hit
}

/**
 * 面板须等模板变量就绪以及手动刷新代次成功结算。普通刷新失败时，已加载的变量仍可用于查询。
 */
export function isGrafanaPanelVarsReady(
  varsReady: boolean,
  dashboardLoading: boolean,
  manualGen = 0,
  settledDashboardManualGen = manualGen,
): boolean {
  return varsReady && !dashboardLoading && settledDashboardManualGen >= manualGen
}

export interface GrafanaManualPanelWork {
  begin: (generation: number) => () => void
  hasPending: (generation: number) => boolean
}

/** 仅跟踪已具备查询条件的手动面板工作，包含并发池中尚未出队的请求。 */
export function createGrafanaManualPanelWork(): GrafanaManualPanelWork {
  const tickets = new Map<number, Set<symbol>>()
  return {
    begin(generation) {
      const pending = tickets.get(generation) ?? new Set<symbol>()
      const ticket = Symbol()
      pending.add(ticket)
      tickets.set(generation, pending)
      return () => {
        if (pending.delete(ticket) && pending.size === 0) tickets.delete(generation)
      }
    },
    hasPending: (generation) => tickets.has(generation),
  }
}

/** 当前手动刷新仍有请求、退避或变量求值时，定时刷新延至下次调度。 */
export function shouldRunGrafanaAutoRefresh({
  elapsedMs,
  intervalMs,
  visible,
  dashboardEnabled,
  manualGen,
  settledDashboardManualGen,
  awaitingDashboard,
  manualVarsPending,
  manualPanelsPending = false,
}: {
  elapsedMs: number
  intervalMs: number
  visible: boolean
  dashboardEnabled: boolean
  manualGen: number
  settledDashboardManualGen: number
  awaitingDashboard: boolean
  manualVarsPending: boolean
  manualPanelsPending?: boolean
}): boolean {
  const manualDashboardPending = manualGen > settledDashboardManualGen && awaitingDashboard
  if (!visible || intervalMs <= 0 || elapsedMs < intervalMs) return false
  return !dashboardEnabled || !(manualDashboardPending || manualVarsPending || manualPanelsPending)
}
