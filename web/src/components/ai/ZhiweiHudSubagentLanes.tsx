// ZhiweiHudSubagentLanes: matte parallel subagent lanes inside ZhiweiInspectorPanel.
// Shows role badge, fallback notice, last_tool_name, recentTools ring buffer, and collapsible summary.
import { AlertTriangle } from 'lucide-react'
import { fmtTokenCount } from '../../lib/sessionListModel'
import { describeTool } from '../../lib/toolLabel'
import type { SubagentLiveItem } from '../../stores/useZhiweiStore'
import { SubagentStatus } from '../../features/zhiwei/SubagentStatus'
import { ZwBadge } from '../../features/zhiwei/ui/primitives'
import { formatSubagentElapsed, getSubagentRoleMeta } from '../../features/zhiwei/workbenchModel'
import { CallChip } from '../motion/CallChip'

export interface ZhiweiHudSubagentLanesProps {
  items: readonly SubagentLiveItem[]
  runningCount: number
  nowMs: number
  focusedSubagentId?: string | null
  expandedSubagents: Readonly<Record<string, boolean>>
  onToggleExpand: (id: string, nextOpen: boolean) => void
}

export function ZhiweiHudSubagentLanes({
  items,
  runningCount,
  nowMs,
  focusedSubagentId,
  expandedSubagents,
  onToggleExpand,
}: ZhiweiHudSubagentLanesProps) {
  if (items.length === 0) return null

  return (
    <section data-cds="ZhiweiHudSubagentLanes" aria-label="子代理泳道" className="flex flex-col gap-2">
      <div className="flex items-center justify-between gap-2 px-0.5">
        <span className="text-caption font-semibold text-[var(--cds-text-tertiary)]">
          子代理
        </span>
        <span className="text-caption text-[var(--cds-text-muted)] tabular-nums">
          {runningCount > 0 ? `${runningCount} 运行中 · 共 ${items.length}` : `${items.length} 个`}
        </span>
      </div>

      <div className="flex flex-col gap-1.5">
        {items.map((item) => {
          const role = getSubagentRoleMeta(item.subagent_type || item.name)
          const toolLabel =
            item.status === 'running' && item.last_tool_name
              ? describeTool(item.last_tool_name, {}).text
              : null
          const isFocused = focusedSubagentId === item.id
          const isRowOpen = Boolean(expandedSubagents[item.id] ?? isFocused)
          const recentTools = item.recentTools ?? []
          const elapsed = formatSubagentElapsed(item, nowMs)

          return (
            <div
              key={item.id}
              className={
                isFocused
                  ? 'rounded-[10px] bg-[var(--cds-tint-interact)] px-3 py-2'
                  : 'cds-card-interactive rounded-[10px] bg-[var(--cds-surface-2)] px-3 py-2 motion-reduce:transition-none'
              }
            >
              <button
                type="button"
                aria-expanded={isRowOpen}
                onClick={() => onToggleExpand(item.id, !isRowOpen)}
                className="w-full flex items-center justify-between gap-2 border-0 bg-transparent p-0 text-left cursor-pointer font-[inherit]"
              >
                <div className="flex items-center gap-1.5 min-w-0 flex-1">
                  <SubagentStatus item={item} />
                  <ZwBadge tone={role.tone}>{role.shortLabel}</ZwBadge>
                  <span className="text-footnote text-[var(--cds-text-secondary)] truncate min-w-0">
                    {toolLabel || item.description || item.summary}
                  </span>
                </div>
                {elapsed && (
                  <span className="text-caption text-[var(--cds-text-tertiary)] tabular-nums shrink-0">{elapsed}</span>
                )}
              </button>

              {item.fallbackReason && (
                <div className="mt-1.5 ml-1.5 border-l border-[var(--cds-warning)] pl-2.5 flex items-center gap-1 text-caption text-[var(--cds-warning)]">
                  <AlertTriangle size={11} aria-hidden="true" className="shrink-0" />
                  <span className="truncate">
                    已回退{item.fallbackToModel ? ` → ${item.fallbackToModel}` : ''}：{item.fallbackReason}
                  </span>
                </div>
              )}

              <div className="cds-grid-collapse" data-open={isRowOpen ? 'true' : 'false'} inert={!isRowOpen}>
                <div className="cds-grid-collapse-inner">
                  <div className="mt-2 ml-1.5 border-l border-[var(--cds-border-subtle)] pl-2.5 flex flex-col gap-1.5 text-caption text-[var(--cds-text-secondary)]">
                    {item.description && (
                      <div className="text-[var(--cds-text-primary)] whitespace-pre-wrap">
                        {item.description}
                      </div>
                    )}
                    {recentTools.length > 0 && (
                      <div className="flex flex-wrap gap-1">
                        {recentTools.slice(-6).map((rt, idx) => (
                          <CallChip
                            key={`${item.id}-rt-${idx}-${rt.name}`}
                            name={describeTool(rt.name, {}).text || rt.name}
                            status={
                              item.status === 'running' && idx === recentTools.length - 1
                                ? 'running'
                                : 'done'
                            }
                            className="text-caption py-0 px-1.5"
                          />
                        ))}
                      </div>
                    )}
                    {item.summary && (
                      <div className="text-[var(--cds-text-secondary)] whitespace-pre-wrap">
                        {item.summary}
                      </div>
                    )}
                    {item.usage && (
                      <div className="flex items-center gap-3 text-[var(--cds-text-muted)] tabular-nums">
                        <span>调用 {item.usage.tool_uses} 次</span>
                        <span>Token {fmtTokenCount(item.usage.total_tokens)}</span>
                      </div>
                    )}
                  </div>
                </div>
              </div>
            </div>
          )
        })}
      </div>
    </section>
  )
}
