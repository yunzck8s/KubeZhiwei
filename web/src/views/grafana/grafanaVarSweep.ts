export interface GrafanaVarSweepState<TDash> {
  dashboard: TDash
  remaining: Set<string>
  selections: Map<string, string[]>
  resolved: Map<string, string[]>
}

export function createOrReuseVarSweep<TDash>(
  current: GrafanaVarSweepState<TDash> | null,
  dashboard: TDash,
  queryVarNames: readonly string[],
): GrafanaVarSweepState<TDash> {
  if (current && current.dashboard === dashboard) {
    return current
  }
  return {
    dashboard,
    remaining: new Set(queryVarNames),
    selections: new Map<string, string[]>(),
    resolved: new Map<string, string[]>(),
  }
}

export function applyUserChangeDuringVarSweep<TDash>(
  sweep: GrafanaVarSweepState<TDash>,
  varName: string,
  nextVals: string[],
  downstreamQueryVarNames: readonly string[],
): { shouldRestartSweep: boolean } {
  sweep.selections.set(varName, nextVals)
  sweep.resolved.delete(varName)
  if (downstreamQueryVarNames.length === 0) {
    return { shouldRestartSweep: false }
  }
  for (const name of downstreamQueryVarNames) {
    sweep.remaining.add(name)
    sweep.selections.delete(name)
    sweep.resolved.delete(name)
  }
  return { shouldRestartSweep: true }
}

export function buildSweepWorkingVars<TDash>(
  baseVars: Record<string, string[]>,
  sweep: GrafanaVarSweepState<TDash>,
): Record<string, string[]> {
  return {
    ...baseVars,
    ...Object.fromEntries(sweep.resolved),
    ...Object.fromEntries(sweep.selections),
  }
}

export function recordSweepVarResolved<TDash>(
  sweep: GrafanaVarSweepState<TDash>,
  varName: string,
  values: string[],
): void {
  sweep.resolved.set(varName, values)
  sweep.remaining.delete(varName)
}
