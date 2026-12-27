// Pure folding and Gantt timing helpers for SubagentTraceWaterfall.
import { describeTool } from '../../lib/toolLabel.ts'

export interface WaterfallToolEntry {
  id: string
  name: string
  input?: unknown
  status: 'running' | 'done' | 'error' | 'denied'
  preview?: string
  parentId?: string | null
  subagentType?: string
  description?: string
  startedAt?: number
  endedAt?: number
  durationMs?: number
}

const READONLY_PREFIXES = [
  'get_',
  'list_',
  'read_',
  'describe_',
  'search_',
  'fetch_',
  'query_',
  'inspect_',
  'show_',
  'logs',
  'glob',
  'grep',
  'ls',
]

export function isReadOnlyToolName(name: string): boolean {
  const lower = name.toLowerCase()
  return READONLY_PREFIXES.some((p) => lower === p || lower.startsWith(p) || lower.includes(`__${p}`))
}

export type FoldedStepEntry =
  | { kind: 'single'; tool: WaterfallToolEntry }
  | { kind: 'group'; key: string; name: string; label: string; tools: WaterfallToolEntry[] }

/**
 * Pure helper folding >=3 consecutive read-only calls of the same tool name.
 */
export function foldConsecutiveReadOnlyTools(tools: readonly WaterfallToolEntry[]): FoldedStepEntry[] {
  const out: FoldedStepEntry[] = []
  let i = 0
  while (i < tools.length) {
    const cur = tools[i]
    if (!isReadOnlyToolName(cur.name)) {
      out.push({ kind: 'single', tool: cur })
      i += 1
      continue
    }
    let j = i + 1
    while (j < tools.length && tools[j].name === cur.name && tools[j].status === cur.status) {
      j += 1
    }
    const runLen = j - i
    if (runLen >= 3) {
      const slice = tools.slice(i, j)
      out.push({
        kind: 'group',
        key: `grp-${cur.id}-${runLen}`,
        name: cur.name,
        label: describeTool(cur.name, {}).text || cur.name,
        tools: slice,
      })
      i = j
    } else {
      out.push({ kind: 'single', tool: cur })
      i += 1
    }
  }
  return out
}

export interface GanttBarLayout {
  leftPct: number
  widthPct: number
  durationMs: number
  isSlow: boolean
}

/**
 * Pure helper computing relative Gantt bar position across a shared [originMs, endMs] span.
 */
export function computeGanttBar(
  startMs: number | undefined,
  endMs: number | undefined,
  explicitDurationMs: number | undefined,
  originMs: number,
  totalSpanMs: number,
  slowThresholdMs = 5000,
): GanttBarLayout {
  const safeSpan = Math.max(totalSpanMs, 1)
  const s = typeof startMs === 'number' && Number.isFinite(startMs) ? startMs : originMs
  const duration =
    typeof explicitDurationMs === 'number' && Number.isFinite(explicitDurationMs)
      ? Math.max(0, explicitDurationMs)
      : typeof endMs === 'number' && Number.isFinite(endMs) && endMs >= s
        ? endMs - s
        : 0
  const leftPct = Math.max(0, Math.min(96, ((s - originMs) / safeSpan) * 100))
  const rawWidth = Math.max(2, (duration / safeSpan) * 100)
  const widthPct = Math.min(100 - leftPct, rawWidth)
  return {
    leftPct,
    widthPct,
    durationMs: duration,
    isSlow: duration > slowThresholdMs,
  }
}
