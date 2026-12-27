// Native CDS 4.0 SubagentTraceWaterfall (zero affectUI Pro).
// Dual view: 步骤清单 (>=3 consecutive read-only calls auto-folded + Markdown embeddedSurface)
//          | 并发瀑布 (880px breakout 3-level tree: Pi Orchestrator -> Parallel Subagents -> MCP Tools
//            with relative Gantt timing bars and >5s slow warnings).
import { useMemo, useState } from 'react'
import { ChevronDown, ChevronRight, GitBranch, List } from 'lucide-react'
import { cn } from '../../lib/cn'
import { describeTool } from '../../lib/toolLabel'
import { useZhiweiClock } from '../../lib/zhiweiClock'
import type { SubagentLiveItem } from '../../stores/useZhiweiStore'
import { Markdown } from '../Markdown'
import { AgentRelay } from '../motion/AgentRelay'
import { CallChip } from '../motion/CallChip'
import { LatticeLoader } from '../motion/LatticeLoader'
import { StatusMark } from '../motion/StatusMark'
import type { StatusMarkState } from '../motion/StatusMark'
import { computeGanttBar, foldConsecutiveReadOnlyTools } from './subagentWaterfallModel'
import type { WaterfallToolEntry } from './subagentWaterfallModel'

export interface SubagentTraceWaterfallProps {
  tools: readonly WaterfallToolEntry[]
  subagents?: Readonly<Record<string, SubagentLiveItem>>
  nowMs?: number
  slowThresholdMs?: number
  defaultView?: 'list' | 'waterfall'
  className?: string
}

function toMarkStatus(st: WaterfallToolEntry['status']): StatusMarkState {
  return st
}

function fmtDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '—'
  if (ms < 1000) return `${Math.round(ms)}ms`
  return `${(ms / 1000).toFixed(ms < 10_000 ? 1 : 0)}s`
}

export function SubagentTraceWaterfall({
  tools,
  subagents,
  nowMs: nowMsProp,
  slowThresholdMs = 5000,
  defaultView = 'list',
  className,
}: SubagentTraceWaterfallProps) {
  const [view, setView] = useState<'list' | 'waterfall'>(defaultView)
  const [expandedGroups, setExpandedGroups] = useState<Record<string, boolean>>({})
  const [expandedToolIds, setExpandedToolIds] = useState<Record<string, boolean>>({})
  const subList = useMemo(
    () => (subagents ? Object.values(subagents).toSorted((a, b) => a.startedAt - b.startedAt) : []),
    [subagents],
  )
  const anyRunning = tools.some((t) => t.status === 'running') || subList.some((s) => s.status === 'running')
  const clockNow = useZhiweiClock(nowMsProp === undefined && anyRunning, 500)
  const nowMs = nowMsProp ?? clockNow
  const folded = useMemo(() => foldConsecutiveReadOnlyTools(tools), [tools])

  const { originMs, totalSpanMs } = useMemo(() => {
    const starts: number[] = []
    const ends: number[] = []
    for (const t of tools) {
      if (typeof t.startedAt === 'number') {
        starts.push(t.startedAt)
        const e =
          typeof t.endedAt === 'number'
            ? t.endedAt
            : typeof t.durationMs === 'number'
              ? t.startedAt + t.durationMs
              : t.status === 'running'
                ? nowMs
                : t.startedAt
        ends.push(e)
      }
    }
    for (const s of subList) {
      starts.push(s.startedAt)
      ends.push(typeof s.endedAt === 'number' ? s.endedAt : s.status === 'running' ? nowMs : s.startedAt)
    }
    if (starts.length === 0) return { originMs: nowMs, totalSpanMs: 1000 }
    const minS = Math.min(...starts)
    const maxE = Math.max(...ends, minS + 100)
    return { originMs: minS, totalSpanMs: Math.max(maxE - minS, 100) }
  }, [tools, subList, nowMs])

  const childToolsBySubagent = useMemo(() => {
    const map = new Map<string, WaterfallToolEntry[]>()
    for (const t of tools) {
      if (t.parentId) {
        const arr = map.get(t.parentId) ?? []
        arr.push(t)
        map.set(t.parentId, arr)
      }
    }
    return map
  }, [tools])

  const rootTools = useMemo(() => tools.filter((t) => !t.parentId), [tools])

  return (
    <div
      data-cds="SubagentTraceWaterfall"
      data-view={view}
      className={cn(
        'zw-prose-breakout rounded-[12px] bg-[var(--cds-surface-2)] ring-1 ring-[var(--cds-border-subtle)] overflow-hidden',
        className,
      )}
    >
      <div className="flex items-center justify-between gap-2 px-3 py-2 border-b border-[var(--cds-border-subtle)]">
        <div className="flex items-center gap-2 min-w-0">
          {anyRunning ? (
            <LatticeLoader size={12} tone="info" />
          ) : (
            <StatusMark status={tools.some((t) => t.status === 'error') ? 'error' : 'done'} size={12} />
          )}
          <AgentRelay
            nodes={[
              { key: 'pi', label: 'Pi 主控', tone: 'clay' },
              ...(subList.length > 0
                ? [{ key: 'sub', label: `${subList.length} 子代理`, tone: 'interact' as const }]
                : []),
              { key: 'mcp', label: `${tools.length} 工具`, tone: 'neutral' },
            ]}
          />
        </div>

        <div
          role="tablist"
          aria-label="执行视图切换"
          className="inline-flex shrink-0 items-center rounded-[7px] bg-[var(--cds-surface-3)] p-0.5"
        >
          <button
            type="button"
            role="tab"
            aria-selected={view === 'list'}
            onClick={() => setView('list')}
            className={cn(
              'inline-flex items-center gap-1 rounded-[5px] border-0 px-2 py-0.5 text-[11px] font-medium cursor-pointer transition-colors',
              view === 'list'
                ? 'bg-[var(--cds-surface-2)] text-[var(--cds-text-primary)] shadow-xs'
                : 'bg-transparent text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-primary)]',
            )}
          >
            <List size={11} aria-hidden="true" />
            <span>步骤清单</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={view === 'waterfall'}
            onClick={() => setView('waterfall')}
            className={cn(
              'inline-flex items-center gap-1 rounded-[5px] border-0 px-2 py-0.5 text-[11px] font-medium cursor-pointer transition-colors',
              view === 'waterfall'
                ? 'bg-[var(--cds-surface-2)] text-[var(--cds-text-primary)] shadow-xs'
                : 'bg-transparent text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-primary)]',
            )}
          >
            <GitBranch size={11} aria-hidden="true" />
            <span>并发瀑布</span>
          </button>
        </div>
      </div>

      {view === 'list' ? (
        <div className="flex flex-col gap-1 p-2.5">
          {folded.map((entry) => {
            if (entry.kind === 'group') {
              const open = Boolean(expandedGroups[entry.key])
              return (
                <div
                  key={entry.key}
                  className="rounded-[8px] bg-[var(--cds-surface-3)] px-2.5 py-1.5"
                >
                  <button
                    type="button"
                    aria-expanded={open}
                    onClick={() =>
                      setExpandedGroups((prev) => ({ ...prev, [entry.key]: !open }))
                    }
                    className="flex w-full items-center justify-between gap-2 border-0 bg-transparent p-0 text-left cursor-pointer"
                  >
                    <span className="inline-flex items-center gap-1.5 min-w-0">
                      {open ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                      <CallChip
                        name={entry.label}
                        status={entry.tools[0].status}
                        count={entry.tools.length}
                      />
                      <span className="text-caption text-[var(--cds-text-tertiary)]">
                        已自动聚合连续只读调用
                      </span>
                    </span>
                  </button>
                  {open && (
                    <div className="mt-1.5 flex flex-col gap-1 pl-4 border-l border-[var(--cds-border-subtle)]">
                      {entry.tools.map((t) => (
                        <div key={t.id} className="flex items-center justify-between gap-2 text-caption">
                          <CallChip
                            name={describeTool(t.name, t.input).text || t.name}
                            status={toMarkStatus(t.status)}
                            durationMs={t.durationMs}
                            slowThresholdMs={slowThresholdMs}
                          />
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )
            }

            const t = entry.tool
            const open = Boolean(expandedToolIds[t.id])
            const desc = describeTool(t.name, t.input).text || t.name
            const dur =
              typeof t.durationMs === 'number'
                ? t.durationMs
                : t.status === 'running' && typeof t.startedAt === 'number'
                  ? Math.max(0, nowMs - t.startedAt)
                  : undefined
            return (
              <div
                key={t.id}
                className="rounded-[8px] px-2 py-1 hover:bg-[var(--cds-surface-3)] transition-colors"
              >
                <div className="flex items-center justify-between gap-2">
                  <button
                    type="button"
                    aria-expanded={open}
                    onClick={() =>
                      setExpandedToolIds((prev) => ({ ...prev, [t.id]: !open }))
                    }
                    className="flex min-w-0 flex-1 items-center gap-1.5 border-0 bg-transparent p-0 text-left cursor-pointer"
                  >
                    {open ? (
                      <ChevronDown size={11} className="shrink-0 text-[var(--cds-text-muted)]" />
                    ) : (
                      <ChevronRight size={11} className="shrink-0 text-[var(--cds-text-muted)]" />
                    )}
                    <CallChip
                      name={desc}
                      status={toMarkStatus(t.status)}
                      durationMs={dur}
                      slowThresholdMs={slowThresholdMs}
                    />
                  </button>
                </div>
                {open && t.preview && (
                  <div className="mt-1.5 ml-4 rounded-[8px] bg-[var(--cds-surface-3)] p-2 text-caption">
                    <Markdown text={t.preview} embeddedSurface />
                  </div>
                )}
              </div>
            )
          })}
        </div>
      ) : (
        <div className="flex flex-col gap-1.5 p-3 overflow-x-auto">
          <div className="grid grid-cols-[minmax(180px,240px)_1fr_56px] items-center gap-3 pb-1 text-[11px] font-medium text-[var(--cds-text-muted)] border-b border-[var(--cds-border-subtle)]">
            <span>执行层级（主控 → 子代理 → 工具）</span>
            <div className="flex items-center justify-between tabular-nums">
              <span>0ms</span>
              <span>{fmtDuration(totalSpanMs / 2)}</span>
              <span>{fmtDuration(totalSpanMs)}</span>
            </div>
            <span className="text-right">耗时</span>
          </div>

          {/* Level 1: Pi Orchestrator root bar */}
          <div className="grid grid-cols-[minmax(180px,240px)_1fr_56px] items-center gap-3 py-0.5">
            <span className="inline-flex items-center gap-1.5 text-caption font-semibold text-[var(--cds-text-primary)] truncate">
              <StatusMark status={anyRunning ? 'running' : 'done'} size={11} />
              <span>Pi Orchestrator</span>
            </span>
            <div className="relative h-2.5 rounded-full bg-[var(--cds-alpha-2)] overflow-hidden">
              <span
                className="absolute inset-y-0 left-0 rounded-full bg-[var(--cds-clay)] opacity-75"
                style={{ width: '100%' }}
              />
            </div>
            <span className="text-right text-[11px] tabular-nums text-[var(--cds-text-tertiary)]">
              {fmtDuration(totalSpanMs)}
            </span>
          </div>

          {/* Level 2: Parallel Subagents + their child tools */}
          {subList.map((sub) => {
            const subEnd =
              typeof sub.endedAt === 'number'
                ? sub.endedAt
                : sub.status === 'running'
                  ? nowMs
                  : sub.startedAt
            const subBar = computeGanttBar(
              sub.startedAt,
              subEnd,
              sub.elapsed_ms,
              originMs,
              totalSpanMs,
              slowThresholdMs,
            )
            const children = childToolsBySubagent.get(sub.tool_use_id ?? sub.id) ?? []
            return (
              <div key={sub.id} className="flex flex-col gap-1">
                <div className="grid grid-cols-[minmax(180px,240px)_1fr_56px] items-center gap-3 pl-3 py-0.5">
                  <span className="inline-flex items-center gap-1.5 text-caption font-medium text-[var(--cds-interact-text)] truncate">
                    <StatusMark status={sub.status} size={11} />
                    <span className="truncate">{sub.name}</span>
                  </span>
                  <div className="relative h-2 rounded-full bg-[var(--cds-alpha-2)] overflow-hidden">
                    <span
                      className={cn(
                        'absolute inset-y-0 rounded-full',
                        subBar.isSlow ? 'bg-[var(--cds-warning)]' : 'bg-[var(--cds-interact)]',
                      )}
                      style={{
                        left: `${subBar.leftPct.toFixed(2)}%`,
                        width: `${subBar.widthPct.toFixed(2)}%`,
                      }}
                    />
                  </div>
                  <span
                    className={cn(
                      'text-right text-[11px] tabular-nums',
                      subBar.isSlow ? 'text-[var(--cds-warning)] font-medium' : 'text-[var(--cds-text-tertiary)]',
                    )}
                  >
                    {fmtDuration(subBar.durationMs)}
                  </span>
                </div>

                {children.map((ct) => {
                  const cEnd =
                    typeof ct.endedAt === 'number'
                      ? ct.endedAt
                      : ct.status === 'running'
                        ? nowMs
                        : ct.startedAt
                  const cBar = computeGanttBar(
                    ct.startedAt,
                    cEnd,
                    ct.durationMs,
                    originMs,
                    totalSpanMs,
                    slowThresholdMs,
                  )
                  return (
                    <div
                      key={ct.id}
                      className="grid grid-cols-[minmax(180px,240px)_1fr_56px] items-center gap-3 pl-7 py-0.5"
                    >
                      <span className="inline-flex items-center gap-1.5 font-mono text-[11px] text-[var(--cds-text-secondary)] truncate">
                        <StatusMark status={toMarkStatus(ct.status)} size={10} />
                        <span className="truncate">{describeTool(ct.name, ct.input).text || ct.name}</span>
                      </span>
                      <div className="relative h-1.5 rounded-full bg-[var(--cds-alpha-2)] overflow-hidden">
                        <span
                          className={cn(
                            'absolute inset-y-0 rounded-full',
                            ct.status === 'error'
                              ? 'bg-[var(--cds-error)]'
                              : cBar.isSlow
                                ? 'bg-[var(--cds-warning)]'
                                : 'bg-[var(--cds-info)]',
                          )}
                          style={{
                            left: `${cBar.leftPct.toFixed(2)}%`,
                            width: `${cBar.widthPct.toFixed(2)}%`,
                          }}
                        />
                      </div>
                      <span
                        className={cn(
                          'text-right text-[11px] tabular-nums',
                          cBar.isSlow ? 'text-[var(--cds-warning)] font-medium' : 'text-[var(--cds-text-muted)]',
                        )}
                      >
                        {fmtDuration(cBar.durationMs)}
                      </span>
                    </div>
                  )
                })}
              </div>
            )
          })}

          {/* Level 3: Root MCP tool invocations */}
          {rootTools.map((t) => {
            const end =
              typeof t.endedAt === 'number'
                ? t.endedAt
                : t.status === 'running'
                  ? nowMs
                  : t.startedAt
            const bar = computeGanttBar(
              t.startedAt,
              end,
              t.durationMs,
              originMs,
              totalSpanMs,
              slowThresholdMs,
            )
            return (
              <div
                key={t.id}
                className="grid grid-cols-[minmax(180px,240px)_1fr_56px] items-center gap-3 pl-3 py-0.5"
              >
                <span className="inline-flex items-center gap-1.5 font-mono text-[11px] text-[var(--cds-text-secondary)] truncate">
                  <StatusMark status={toMarkStatus(t.status)} size={10} />
                  <span className="truncate">{describeTool(t.name, t.input).text || t.name}</span>
                </span>
                <div className="relative h-1.5 rounded-full bg-[var(--cds-alpha-2)] overflow-hidden">
                  <span
                    className={cn(
                      'absolute inset-y-0 rounded-full',
                      t.status === 'error'
                        ? 'bg-[var(--cds-error)]'
                        : bar.isSlow
                          ? 'bg-[var(--cds-warning)]'
                          : 'bg-[var(--cds-info)]',
                    )}
                    style={{
                      left: `${bar.leftPct.toFixed(2)}%`,
                      width: `${bar.widthPct.toFixed(2)}%`,
                    }}
                  />
                </div>
                <span
                  className={cn(
                    'text-right text-[11px] tabular-nums',
                    bar.isSlow ? 'text-[var(--cds-warning)] font-medium' : 'text-[var(--cds-text-muted)]',
                  )}
                >
                  {fmtDuration(bar.durationMs)}
                </span>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
