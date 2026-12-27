// 3.2 交错过程与正文时间线 (InterleavedTurnStream) · Open Claude UI (CDS 2.0)
// 基于 projectTurnSegments 将交错的 thinking / tool_group 片段聚合为单行默认收起的过程胶囊，
// 仅在出现非空正文 prose 时分段，保持中间思考与工具调用按时序串联。
import { Fragment } from 'react'
import type { AssistantBlock } from '../../lib/sessionListModel'
import { projectTurnSegments } from '../../lib/turnActivityModel'
import { Markdown } from '../Markdown'
import type { McpToolDecisionItem } from './McpToolDecisionCard'
import { ThinkingAccordion } from './ThinkingAccordion'
import { TurnProcessTimeline } from './TurnProcessTimeline'
import type { TimelineToolItem } from './TurnProcessTimeline'

export function InterleavedTurnStream({
  blocks,
  tools,
  confirms,
  streaming,
  onOpenArtifact,
  onNavigate,
  knownWorkspaceFiles,
}: {
  blocks: readonly AssistantBlock[]
  tools: readonly TimelineToolItem[]
  confirms: readonly McpToolDecisionItem[]
  streaming: boolean
  onOpenArtifact?: (path: string) => void
  onNavigate?: (href: string) => void
  knownWorkspaceFiles?: readonly string[]
}) {
  const toolById = new Map<string, TimelineToolItem>()
  const childrenByParent = new Map<string, TimelineToolItem[]>()
  for (const t of tools) {
    toolById.set(t.id, t)
    if (t.parentId) {
      const arr = childrenByParent.get(t.parentId) ?? []
      arr.push(t)
      childrenByParent.set(t.parentId, arr)
    }
  }
  const confirmById = new Map(confirms.map((c) => [c.tool_use_id, c]))

  const segments = projectTurnSegments(blocks)
  let lastThinkingOnlyIndex = -1
  for (let i = 0; i < segments.length; i++) {
    if (segments[i].kind === 'thinking_only') lastThinkingOnlyIndex = i
  }

  const seenTopToolIds = new Set<string>()
  const seenConfirmIds = new Set<string>()

  const rendered = segments.map((seg, idx) => {
    const isLastSeg = idx === segments.length - 1

    if (seg.kind === 'prose') {
      return (
        <Markdown
          key={seg.id}
          text={seg.text}
          streaming={streaming && isLastSeg}
          onOpenArtifact={onOpenArtifact}
          onNavigate={onNavigate}
          knownWorkspaceFiles={knownWorkspaceFiles}
        />
      )
    }

    if (seg.kind === 'thinking_only') {
      return (
        <Fragment key={seg.id}>
          {seg.blocks.map((b, bIdx) => (
            <ThinkingAccordion
              key={b.id}
              text={b.text}
              isThinkingLive={Boolean(streaming && b.live)}
              turnStreaming={streaming}
              showCompactPreview={idx === lastThinkingOnlyIndex && bIdx === seg.blocks.length - 1}
              thinkingSince={b.thinkingSince}
              thinkingDurationMs={b.durationMs}
            />
          ))}
        </Fragment>
      )
    }

    const groupTools: TimelineToolItem[] = []
    const groupConfirms: McpToolDecisionItem[] = []
    for (const id of seg.toolIds) {
      const t = toolById.get(id)
      if (t) {
        seenTopToolIds.add(t.id)
        groupTools.push(t)
        const children = childrenByParent.get(t.id)
        if (children && children.length > 0) {
          for (const ch of children) {
            seenTopToolIds.add(ch.id)
            groupTools.push(ch)
          }
        }
      }
      const c = confirmById.get(id)
      if (c) {
        seenConfirmIds.add(c.tool_use_id)
        groupConfirms.push(c)
      }
    }

    if (groupTools.length === 0 && groupConfirms.length === 0) {
      const fallbackThinking = seg.steps.filter((s) => s.kind === 'thinking' && s.text?.trim())
      if (fallbackThinking.length === 0) return null
      return (
        <Fragment key={seg.id}>
          {fallbackThinking.map((s) => (
            <ThinkingAccordion
              key={s.id}
              text={s.text ?? ''}
              isThinkingLive={Boolean(streaming && s.live)}
              turnStreaming={streaming}
              showCompactPreview={false}
              thinkingSince={s.thinkingSince}
              thinkingDurationMs={s.durationMs}
            />
          ))}
        </Fragment>
      )
    }

    const groupHasActive =
      groupTools.some((t) => t.status === 'running') ||
      groupConfirms.some((c) => c.status === 'pending' || c.status === 'running') ||
      seg.hasLiveThinking

    return (
      <TurnProcessTimeline
        key={seg.id}
        tools={groupTools}
        confirms={groupConfirms}
        streaming={Boolean(streaming && (groupHasActive || isLastSeg))}
        steps={seg.steps}
        hasLiveThinking={seg.hasLiveThinking}
        liveThinkingSince={seg.liveThinkingSince}
        thinkingDurationMs={seg.thinkingDurationMs}
        onOpenArtifact={onOpenArtifact}
      />
    )
  })

  const orphanTools = tools.filter((t) => !seenTopToolIds.has(t.id))
  const orphanConfirms = confirms.filter((c) => !seenConfirmIds.has(c.tool_use_id))

  return (
    <div data-cds="InterleavedTurnStream">
      {rendered}
      {(orphanTools.length > 0 || orphanConfirms.length > 0) && (
        <TurnProcessTimeline
          tools={orphanTools}
          confirms={orphanConfirms}
          streaming={streaming}
          onOpenArtifact={onOpenArtifact}
        />
      )}
    </div>
  )
}
