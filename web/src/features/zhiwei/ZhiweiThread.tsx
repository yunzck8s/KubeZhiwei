import { usePersonalMemoryTarget } from './useSessionMemoryPolicy'
import { useZhiweiMemoryEvents } from '../../stores/useZhiweiMemoryEvents'
import { Alert } from '../../components/ui/alert'
import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { shallow } from 'zustand/vanilla/shallow'
import { ThreadPrimitive, useExternalStoreRuntime } from '@assistant-ui/react'
import { ArrowDown, CircleCheck } from 'lucide-react'
import type { AiProvider, TroubleshootingExperience } from '../../api/ai'
import { useZhiweiStore } from '../../stores/useZhiweiStore'
import { useClaudeScrollPinning } from '../../hooks/useClaudeScrollPinning'
import {
  buildFallbackBlocksFromMessage,
  effectiveToolsOf,
  fmtTokenCount,
} from '../../lib/sessionListModel'
import { sanitizeKubeaNavTarget } from '../../lib/navSanitize'
import { resolveAssistantStreamingState } from '../../lib/streamingState'
import { projectTurnSegments } from '../../lib/turnActivityModel'
import { indexTurnPresentation, type TurnPresentation } from '../../lib/turnCompletion'
import type {
  MaxTurnsPausedState,
  QuotaAlertState,
  SubagentFallbackState,
  SubagentLiveItem,
  TurnUsageBreakdown,
  ZhiweiChatMessage,
} from '../../stores/useZhiweiStore'
import { AiInlineErrorAlert } from '../../components/ai/AiInlineErrorAlert'
import {
  AssistantMessageBubble,
  UserMessageBubble,
} from '../../components/ai/ChatMessageBubbles'
import { McpToolDecisionCard } from '../../components/ai/McpToolDecisionCard'
import { MessageActionBar } from '../../components/ai/MessageActionBar'
import { MessageMetricsFooter, type MetricsExtraRow } from '../../components/ai/MessageMetricsFooter'
import { ThinkingAccordion } from '../../components/ai/ThinkingAccordion'
import { TurnProcessTimeline } from '../../components/ai/TurnProcessTimeline'
import type { TimelineToolItem } from '../../components/ai/TurnProcessTimeline'
import { SourceStack } from '../../components/motion/SourceStack'
import type { SourceStackItem } from '../../components/motion/SourceStack'
import { ZwAssistantProvider } from './ui/primitives'
import { ExperienceProposalCard } from './ExperienceProposalCard'
import { MessageEvidenceRecallList } from './EvidenceRecallCard'
import { MessageMemorySignals } from './MessageMemorySignals'
import { SaveAsMemoryDialog } from './SaveAsMemoryDialog'
import { MessageLogExportList } from '../../components/ai/LogExportDownloadCard'
import { LiveSubagentGrid } from './LiveSubagentGrid'
import { MaxTurnsPausedCard } from './MaxTurnsPausedCard'
import { QuotaExhaustedBanner } from './QuotaExhaustedBanner'
import { StreamdownMessage } from './StreamdownMessage'
import { TurnArtifactBar } from './TurnArtifactBar'
import { TurnProcessGroup } from './TurnProcessGroup'
import {
  computeMainSubagentSummary,
  countTurnSubagents,
  formatCurrencyAmount,
  formatRoleCostLabel,
  hasConclusionMarker,
  resolveTurnStructure,
} from './workbenchModel'
import { collectTurnArtifactsForMessage, type ClassifiedOutputFile } from './zhiweiHudModel'
interface ZhiweiThreadProps {
  sessionId: string
  activeTurnId?: string | null
  messages: ZhiweiChatMessage[]
  streaming: boolean
  readOnly?: boolean
  hideHistoryReadFailedAlert?: boolean
  subagents: Record<string, SubagentLiveItem>
  subagentFallback?: SubagentFallbackState | null
  maxTurnsPaused: MaxTurnsPausedState | null
  quotaAlert: QuotaAlertState | null
  proposedExperiences: TroubleshootingExperience[]
  usageBreakdown?: TurnUsageBreakdown
  providers: AiProvider[]
  providerId: string
  switchFor: number | null
  switchPid: string
  knownWorkspaceFiles?: readonly string[]
  classifiedOutputs?: ReadonlyArray<ClassifiedOutputFile>
  turnDeliverablesByMsgIdx?: Readonly<Record<number, string[]>>
  onEditResend: (cleanText: string) => void
  onSendPrompt: (text: string) => void
  onStop: () => void
  onOpenArtifact: (path: string) => void
  onDownloadArtifact?: (path: string) => void
  onNavigate: (href: string) => void
  onMarkConfirmStale: (toolUseId: string, turnId?: string) => void
  onConfirmDecided: (
    toolUseId: string,
    decision: 'allow' | 'allow_always' | 'deny',
    reason?: string,
    answers?: Record<string, string>,
    turnId?: string,
  ) => void
  onChangeSwitchPid: (pid: string) => void
  onStartSwitch: (msgIndex: number) => void
  onConfirmSwitch: () => void
  onCancelSwitch: () => void
  onInspectSubagent?: (subagentId: string) => void
  onContinueMaxTurns: () => void
  onSummarizeNow: () => void
  onExperiencePublished: (updated: TroubleshootingExperience) => void
  onOpenMemoryPanel: (tab?: 'personal' | 'experiences') => void
  onOpenModelPicker: () => void
  onOpenModelsPanel: () => void
  onErrorNotice?: (msg: string) => void
}
// 工作台回调依赖当前会话。历史行复用函数引用，点击时仍调用最近一次提交的处理器。
function useThreadAction<Args extends unknown[]>(action: (...args: Args) => void) {
  const latest = useRef(action)
  useLayoutEffect(() => { latest.current = action }, [action])
  return useCallback((...args: Args) => latest.current(...args), [])
}

function middleEllipsis(text: string, maxLen = 32): string {
  if (text.length <= maxLen) return text
  const keepHead = Math.max(8, Math.ceil((maxLen - 1) * 0.58))
  const keepTail = Math.max(5, maxLen - 1 - keepHead)
  return `${text.slice(0, keepHead)}…${text.slice(-keepTail)}`
}

const UserRow = memo(UserMessageBubble)

const ZhiweiAssistantMessageBody = memo(function ZhiweiAssistantMessageBody({
  m,
  turnPart,
  processStreaming,
  processInterruption,
  processRecoveredAt,
  idx,
  history,
  onDraft,
  retryUserText,
  isLastAssistant,
  sessionId,
  activeTurnId,
  streaming,
  readOnly,
  hideHistoryReadFailedAlert,
  subagents,
  splitMetrics,
  providers,
  providerId,
  switchFor,
  switchPid,
  knownWorkspaceFiles,
  classifiedOutputs,
  turnDeliverablesByMsgIdx,
  onOpenArtifact,
  onDownloadArtifact,
  onNavigate,
  confirmActions,
  onChangeSwitchPid,
  onStartSwitch,
  onConfirmSwitch,
  onCancelSwitch,
  onOpenMemoryPanel,
}: TurnPresentation & {
  m: ZhiweiChatMessage
  idx: number
  history?: React.ComponentProps<typeof MessageActionBar>['history']
  onDraft: (text: string) => void
  retryUserText: string
  isLastAssistant: boolean
  sessionId: string
  activeTurnId?: string | null
  streaming: boolean
  readOnly?: boolean
  hideHistoryReadFailedAlert?: boolean
  subagents: Record<string, SubagentLiveItem>
  splitMetrics?: ReturnType<typeof computeMainSubagentSummary>
  providers: AiProvider[]
  providerId: string
  switchFor: number | null
  switchPid: string
  knownWorkspaceFiles?: readonly string[]
  classifiedOutputs?: ReadonlyArray<ClassifiedOutputFile>
  turnDeliverablesByMsgIdx?: Readonly<Record<number, string[]>>
  onOpenArtifact: (path: string) => void
  onDownloadArtifact?: (path: string) => void
  onNavigate: (href: string) => void
  confirmActions?: Pick<ZhiweiThreadProps, 'onMarkConfirmStale' | 'onConfirmDecided'>
  onChangeSwitchPid: (pid: string) => void
  onStartSwitch: (msgIndex: number) => void
  onConfirmSwitch: () => void
  onCancelSwitch: () => void
  onOpenMemoryPanel?: (tab?: 'personal' | 'experiences') => void
}) {
  const memoryCluster = usePersonalMemoryTarget(sessionId)
  const [saveMemOpen, setSaveMemOpen] = useState(false)
  const isStreamingMsg = Boolean(m.streaming)
  const segs = m.segs && m.segs.length > 0 ? m.segs : m.text ? [m.text] : []
  const bodyMd = segs.filter((t) => t.trim()).join('\n\n')
  const bodyText = m.tools.length > 0 || m.confirms.length > 0 ? (segs[segs.length - 1] ?? '') : m.text
  const isThinkingLive = isStreamingMsg && m.thinkingSince != null
  const firstPendingConfirmId = m.confirms.find((c) => c.status === 'pending')?.tool_use_id

  const canDraft = !streaming && !readOnly && !!retryUserText
  const retry = canDraft ? () => onDraft(retryUserText) : undefined

  const turnArtifacts = useMemo(
    () =>
      classifiedOutputs?.length
        ? collectTurnArtifactsForMessage({
            msg: m,
            msgIndex: idx,
            isLastAssistant,
            classifiedOutputs,
            turnDeliverablesByMsgIdx,
          })
        : [],
    [classifiedOutputs, m, idx, isLastAssistant, turnDeliverablesByMsgIdx],
  )
  const allTurnTools = effectiveToolsOf(m)
  const sourceItems = useMemo((): SourceStackItem[] => {
    const out: SourceStackItem[] = []
    const seen = new Set<string>()
    const push = (item: SourceStackItem) => {
      if (seen.has(item.id)) return
      seen.add(item.id)
      out.push(item)
    }
    for (const art of turnArtifacts) {
      push({ id: `file:${art.path}`, label: art.path.split('/').pop() || art.path, kind: 'file', path: art.path })
    }
    for (const t of allTurnTools) {
      const inp = t.input
      if (!inp || typeof inp !== 'object' || Array.isArray(inp)) continue
      const rec = inp as Record<string, unknown>
      if (typeof rec.file_path === 'string' && rec.file_path.trim()) {
        const p = rec.file_path.trim()
        push({ id: `file:${p}`, label: p.split('/').pop() || p, kind: 'file', path: p })
      }
      const resName =
        (typeof rec.pod === 'string' && rec.pod.trim()) ||
        (typeof rec.deployment === 'string' && rec.deployment.trim()) ||
        (typeof rec.service === 'string' && rec.service.trim()) ||
        (typeof rec.node === 'string' && rec.node.trim()) ||
        ''
      if (resName) {
        const kind = /log/i.test(t.name) ? 'log' : /alert/i.test(t.name) ? 'alert' : 'resource'
        const nsRaw = typeof rec.namespace === 'string' && rec.namespace.trim() ? rec.namespace.trim() : ''
        const ns = nsRaw ? `${nsRaw}/` : ''
        const full = `${ns}${resName}`
        let href: string | undefined
        if (kind === 'log') {
          const params = new URLSearchParams()
          if (nsRaw) params.set('namespace', nsRaw)
          if (typeof rec.pod === 'string' && rec.pod.trim()) params.set('pod', rec.pod.trim())
          const qs = params.toString()
          href = qs ? `/logs?${qs}` : '/logs'
        } else if (kind === 'alert') {
          href = '/alerts'
        } else if (typeof rec.node === 'string' && rec.node.trim()) {
          href = `/nodes/${encodeURIComponent(rec.node.trim())}`
        } else if (typeof rec.deployment === 'string' && rec.deployment.trim() && nsRaw) {
          href = `/workloads/Deployment/${encodeURIComponent(nsRaw)}/${encodeURIComponent(rec.deployment.trim())}`
        } else if (typeof rec.pod === 'string' && rec.pod.trim() && nsRaw) {
          href = `/workloads/Pod/${encodeURIComponent(nsRaw)}/${encodeURIComponent(rec.pod.trim())}`
        } else if (typeof rec.service === 'string' && rec.service.trim()) {
          href = '/services/services'
        } else {
          href = '/workloads/pods'
        }
        const safeHref = sanitizeKubeaNavTarget(href) ?? undefined
        push({ id: `${kind}:${full}`, label: middleEllipsis(resName, 32), detail: full, kind, href: safeHref })
      }
    }
    return out
  }, [turnArtifacts, allTurnTools])
  const hasToolErrorOrDeny =
    allTurnTools.some((t) => t.status === 'error' || t.status === 'denied') ||
    m.confirms.some((c) => c.status === 'error' || c.status === 'denied' || c.status === 'timeout')

  const streamingState = isStreamingMsg
    ? resolveAssistantStreamingState({
        tools: m.tools,
        confirms: m.confirms,
        bodyText,
        thinking: m.thinking,
        isThinkingLive,
        turnStartedAt: m.startedAt,
        thinkingSince: m.thinkingSince,
        writingSince: m.writingSince,
      })
    : undefined

  const resolvedBlocks = m.blocks && m.blocks.length > 0 ? m.blocks : buildFallbackBlocksFromMessage(m)
  const segments = projectTurnSegments(resolvedBlocks)

  const toolById = new Map<string, TimelineToolItem>()
  const childrenByParent = new Map<string, TimelineToolItem[]>()
  for (const t of m.tools) {
    toolById.set(t.id, t)
    if (t.parentId) {
      const arr = childrenByParent.get(t.parentId) ?? []
      arr.push(t)
      childrenByParent.set(t.parentId, arr)
    }
  }
  const confirmById = new Map(m.confirms.map((c) => [c.tool_use_id, c]))
  let lastThinkingOnlyIndex = -1
  for (let i = 0; i < segments.length; i++) {
    if (segments[i].kind === 'thinking_only') lastThinkingOnlyIndex = i
  }
  const hasVisibleTurnError = Boolean(
    m.error && !(hideHistoryReadFailedAlert && m.error.code === 'history_read_failed'),
  )
  const interruption = hasVisibleTurnError ? 'error' : processInterruption ?? m.interruption
  // 回合有可渲染的工具分段、且回合已完成（非流式且未报错中断）且最后一个可渲染分段是正文时，该正文为「结论」。
  // 流式期间仅「【结论】」开头的末段正文提前标记，避免多步工具调用间的过程播报误显「结论与建议」随后又收回过程轨置灰。
  const isRenderableGroup = (seg: (typeof segments)[number]) =>
    seg.kind === 'activity_group' && seg.toolIds.some((id) => toolById.has(id) || confirmById.has(id))
  const { hasProcess, conclusionIndex } = resolveTurnStructure(
    segments.map((seg) => ({
      kind: seg.kind,
      renderable: isRenderableGroup(seg),
      conclusionMarker: seg.kind === 'prose' && hasConclusionMarker(seg.text),
    })),
    {
      streaming: isStreamingMsg,
      hasRunningTool: allTurnTools.some((t) => t.status === 'running'),
      hasPendingConfirm: m.confirms.some((cf) => cf.status === 'pending'),
      interrupted: Boolean(interruption),
      turnPart: m.historyUnconfirmed || m.replayTruncated ? 'pending' : turnPart,
    },
  )
  // 流式期间只有「【结论】」开头的末段正文会提前落位，过程组随之直接收起。
  const conclusionSettledEarly = isStreamingMsg && conclusionIndex !== -1
  const processEndIndex = conclusionIndex === -1 ? segments.length : conclusionIndex
  // 单次工具失败只在未产出结论时影响摘要，失败详情始终保留在时间线中。
  const hasTurnConclusion = conclusionIndex !== -1 || turnPart === 'process'
  const railStreaming = processStreaming ?? isStreamingMsg
  const failedWithoutConclusion = !railStreaming && !hasTurnConclusion && hasToolErrorOrDeny

  const renderSegment = (seg: (typeof segments)[number], sIdx: number) => {
    const isLastSeg = sIdx === segments.length - 1
    if (seg.kind === 'prose') {
      return (
        <StreamdownMessage
          key={seg.id}
          text={seg.text}
          streaming={isStreamingMsg && isLastSeg}
          onOpenArtifact={onOpenArtifact}
          onNavigate={onNavigate}
          knownWorkspaceFiles={knownWorkspaceFiles}
        />
      )
    }
    if (seg.kind === 'thinking_only') {
      return (
        <div key={seg.id} className="zw-prose-measure">
          {seg.blocks.map((b, bIdx) => (
            <ThinkingAccordion
              key={b.id}
              text={b.text}
              isThinkingLive={Boolean(isStreamingMsg && b.live)}
              turnStreaming={isStreamingMsg}
              showCompactPreview={sIdx === lastThinkingOnlyIndex && bIdx === seg.blocks.length - 1}
              thinkingSince={b.thinkingSince}
              thinkingDurationMs={b.durationMs}
            />
          ))}
        </div>
      )
    }

    const groupTools: TimelineToolItem[] = []
    const groupConfirms = []
    for (const id of seg.toolIds) {
      const t = toolById.get(id)
      if (t) {
        groupTools.push(t)
        const children = childrenByParent.get(t.id)
        if (children) groupTools.push(...children)
      }
      const c = confirmById.get(id)
      if (c) groupConfirms.push(c)
    }

    if (groupTools.length === 0 && groupConfirms.length === 0) return null

    const groupHasActive =
      groupTools.some((t) => t.status === 'running') ||
      groupConfirms.some((c) => c.status === 'pending' || c.status === 'running') ||
      seg.hasLiveThinking

    return (
      <div key={seg.id} className="zw-prose-measure">
        <TurnProcessTimeline
          tools={groupTools}
          confirms={groupConfirms}
          streaming={Boolean(isStreamingMsg && (groupHasActive || isLastSeg))}
          steps={seg.steps}
          hasLiveThinking={seg.hasLiveThinking}
          liveThinkingSince={seg.liveThinkingSince}
          thinkingDurationMs={seg.thinkingDurationMs}
          subagents={subagents}
          onOpenArtifact={onOpenArtifact}
        />
      </div>
    )
  }

  const renderableSegments = segments
    .map((seg, sIdx) => ({ seg, sIdx }))
    .filter(({ seg }) => !(seg.kind === 'activity_group' && !isRenderableGroup(seg)))
  const processSegments = hasProcess
    ? renderableSegments.filter(({ sIdx }) => sIdx !== conclusionIndex && sIdx < processEndIndex)
    : []
  const postProcessSegments = hasProcess
    ? renderableSegments.filter(({ sIdx }) => sIdx === conclusionIndex || sIdx >= processEndIndex)
    : renderableSegments

  return (
    <AssistantMessageBubble
      assistantLabel="知微助手"
      meta={m.meta || undefined}
      streaming={isStreamingMsg}
      streamingStatus={streamingState?.label}
      streamingStateKey={streamingState?.key}
      streamingSince={streamingState?.since}
      rawMarkdown={bodyMd}
      durationMs={m.durationMs}
      durationApiMs={m.durationApiMs}
      ttftMs={m.ttftMs}
      decodeDurationMs={m.decodeDurationMs}
      tokensPerSec={m.tokensPerSec}
      usage={m.usage}
      costUSD={m.costUSD}
      costStatus={m.costStatus}
      costIncomplete={m.costIncomplete}
      unpricedSteps={m.unpricedSteps}
      writeFailedSteps={m.writeFailedSteps}
      costsByCurrency={m.costsByCurrency}
      onRetry={retry}
      actionBarSlot={
        !isStreamingMsg && bodyMd.trim().length > 0 ? (
          <MessageActionBar
            copyText={bodyMd}
            history={history}
            onRegenerate={retry}
            onSaveAsMemory={!readOnly && memoryCluster !== null ? () => setSaveMemOpen(true) : undefined}
            onFeedback={canDraft ? (kind) => {
              const subject = retryUserText.length > 80 ? retryUserText.slice(0, 80) + '…' : retryUserText
              const answer = history ? `第${history.position + 1}条回复` : '回复'
              const followUp = kind === 'up'
                ? '这个建议有帮助，请给出验证步骤和预期结果。'
                : '这次没有解决问题，请重新核对证据并分析其他可能原因。'
              onDraft(`关于「${subject}」的${answer}，${followUp}`)
            } : undefined}
            metricsSlot={(() => {
              const summaryParts: string[] = []
              const extraRows: MetricsExtraRow[] = []
              if (m.durationMs && m.durationMs > 0) {
                const sec = Math.max(1, Math.round(m.durationMs / 1000))
                summaryParts.push(sec < 60 ? `${sec}s` : `${Math.floor(sec / 60)}m${sec % 60}s`)
              }
              if (isLastAssistant && splitMetrics?.hasData) {
                const mainCostLabel = formatRoleCostLabel({
                  costs: splitMetrics.mainCostsByCurrency,
                  freeSteps: splitMetrics.mainFreeSteps,
                  unpricedSteps: splitMetrics.mainUnpricedSteps,
                  writeFailedSteps: splitMetrics.mainWriteFailedSteps,
                })
                const subCostLabel = formatRoleCostLabel({
                  costs: splitMetrics.subCostsByCurrency,
                  freeSteps: splitMetrics.subFreeSteps,
                  unpricedSteps: splitMetrics.subUnpricedSteps,
                  writeFailedSteps: splitMetrics.subWriteFailedSteps,
                })
                const totalStatusLabel = formatRoleCostLabel({
                  costs: {},
                  unpricedSteps: splitMetrics.unpricedSteps,
                  writeFailedSteps: splitMetrics.writeFailedSteps,
                  costStatus: splitMetrics.costStatus,
                  costIncomplete: splitMetrics.costIncomplete,
                })
                if (splitMetrics.mainSteps > 0) summaryParts.push(`${splitMetrics.mainSteps} 步`)
                if (mainCostLabel) {
                  summaryParts.push(mainCostLabel.text)
                  extraRows.push({
                    label: '主代理',
                    value: `${splitMetrics.mainSteps} 步 · ${fmtTokenCount(splitMetrics.mainTokens)} tok · ${mainCostLabel.text}`,
                    tone: mainCostLabel.tone,
                  })
                } else if (splitMetrics.mainSteps > 0 || splitMetrics.mainTokens > 0) {
                  extraRows.push({
                    label: '主代理',
                    value: `${splitMetrics.mainSteps} 步 · ${fmtTokenCount(splitMetrics.mainTokens)} tok`,
                  })
                }
                if (splitMetrics.hasSubagent) {
                  extraRows.push({
                    label: '子代理',
                    value: `${splitMetrics.subSteps} 步 · ${fmtTokenCount(splitMetrics.subTokens)} tok${subCostLabel ? ` · ${subCostLabel.text}` : ''}`,
                    tone: subCostLabel?.tone,
                  })
                }
                if (!mainCostLabel && !subCostLabel && typeof splitMetrics.totalFallbackCostUsd === 'number' && splitMetrics.totalFallbackCostUsd > 0) {
                  const totalText = formatCurrencyAmount(splitMetrics.totalFallbackCostUsd, 'USD')
                  summaryParts.push(totalText)
                  extraRows.push({ label: '会话总计', value: totalText })
                }
                if (totalStatusLabel && totalStatusLabel.tone !== 'default') {
                  extraRows.push({ label: '计费状态', value: totalStatusLabel.text, tone: totalStatusLabel.tone })
                }
              }
              return (
                <MessageMetricsFooter
                  compact
                  durationMs={m.durationMs}
                  durationApiMs={m.durationApiMs}
                  ttftMs={m.ttftMs}
                  decodeDurationMs={m.decodeDurationMs}
                  tokensPerSec={m.tokensPerSec}
                  usage={m.usage}
                  costUSD={m.costUSD}
                  costStatus={m.costStatus}
                  costIncomplete={m.costIncomplete}
                  unpricedSteps={m.unpricedSteps}
                  writeFailedSteps={m.writeFailedSteps}
                  costsByCurrency={m.costsByCurrency}
                  meta={m.meta || undefined}
                  compactSummaryParts={summaryParts.length > 0 ? summaryParts : undefined}
                  extraRows={extraRows.length > 0 ? extraRows : undefined}
                  disclaimer="AI 诊断建议仅供参考，生产变更前请核实证据与影响范围"
                />
              )
            })()}
            className="zw-prose-measure"
          />
        ) : undefined
      }
    >
      {m.replayTruncated && (
        <div className="zw-prose-measure my-1 text-body font-medium text-[var(--cds-warning)]">
          本轮内容较多，服务端回放缓冲已截断，上方可能缺少前半段过程。
        </div>
      )}

      {hasProcess && processSegments.length > 0 && (
        <TurnProcessGroup
          streaming={railStreaming}
          settledEarly={conclusionSettledEarly}
          hasConclusion={hasTurnConclusion}
          recoveredAt={processRecoveredAt ?? m.recoveredAt}
          hasPendingConfirm={m.confirms.some((cf) => cf.status === 'pending')}
          interruption={interruption ?? (failedWithoutConclusion ? 'error' : undefined)}
          totalTools={allTurnTools.length}
          subagentCount={countTurnSubagents(allTurnTools, subagents)}
          durationMs={m.durationMs}
        >
          {processSegments.map(({ seg, sIdx }) => (
            <div key={seg.id} className="zw-turn-step" data-process="true">
              {renderSegment(seg, sIdx)}
            </div>
          ))}
        </TurnProcessGroup>
      )}

      {postProcessSegments.map(({ seg, sIdx }) => {
        const isConclusion = sIdx === conclusionIndex
        return (
          <div
            key={seg.id}
            className="zw-turn-step"
            data-conclusion={isConclusion ? 'true' : undefined}
            data-live={isConclusion && isStreamingMsg ? 'true' : undefined}
          >
            {isConclusion && (
              <div className="zw-turn-answer-head">
                <CircleCheck size={14} aria-hidden="true" />
                <span>结论与建议</span>
              </div>
            )}
            {renderSegment(seg, sIdx)}
          </div>
        )
      })}

      {confirmActions && m.confirms
        .filter((cf) => cf.status === 'pending')
        .map((cf) => {
          const cardTurnId = activeTurnId && (!cf.turnId || cf.turnId === activeTurnId) ? activeTurnId : undefined
          return (
            <div key={`${cardTurnId ?? ''}:${cf.tool_use_id}`} className="zw-prose-measure">
              <McpToolDecisionCard
                item={cardTurnId ? cf : { ...cf, turnId: undefined }}
                sessionId={sessionId}
                turnId={cardTurnId}
                readOnly={readOnly}
                onStale={confirmActions.onMarkConfirmStale}
                onDecided={confirmActions.onConfirmDecided}
                hotkeyEnabled={cf.tool_use_id === firstPendingConfirmId}
              />
            </div>
          )
        })}

      {hasVisibleTurnError && m.error && (
        <div className="zw-prose-measure">
          <AiInlineErrorAlert
            error={m.error}
            providers={readOnly ? [] : providers}
            providerId={providerId}
            switching={switchFor === idx}
            switchPid={switchPid}
            onChangeSwitchPid={onChangeSwitchPid}
            onStartSwitch={() => onStartSwitch(idx)}
            onConfirmSwitch={onConfirmSwitch}
            onCancelSwitch={onCancelSwitch}
          />
        </div>
      )}

      {!isStreamingMsg && sessionId && <MessageMemorySignals sessionId={sessionId} turnId={m.turnId} onOpenMemoryPanel={onOpenMemoryPanel} />}
      {saveMemOpen && memoryCluster !== null && <SaveAsMemoryDialog open initialCluster={memoryCluster} text={bodyMd} onClose={() => setSaveMemOpen(false)} />}
      {!isStreamingMsg && sessionId && (
        <MessageEvidenceRecallList sessionId={sessionId} tools={allTurnTools} />
      )}
      {!isStreamingMsg && sessionId && (
        <MessageLogExportList sessionId={sessionId} tools={allTurnTools} />
      )}

      {!isStreamingMsg && sourceItems.length > 0 && (
        <SourceStack
          items={sourceItems}
          collapsible
          className="zw-prose-measure mt-2"
          onSelect={(item) => {
            if (item.path) {
              onOpenArtifact(item.path)
            } else if (item.href) {
              const safe = sanitizeKubeaNavTarget(item.href)
              if (safe) onNavigate(safe)
            }
          }}
        />
      )}

      {turnArtifacts.length > 0 && (
        <div className="zw-prose-measure">
          <TurnArtifactBar
            items={turnArtifacts}
            onOpenArtifact={onOpenArtifact}
            onDownloadArtifact={onDownloadArtifact}
          />
        </div>
      )}
    </AssistantMessageBubble>
  )
}, (prev, next) => {
  if (prev.m !== next.m) return false
  // 面板从流式会话重建文件数组，按文件内容判断是否需要刷新历史链接与未读点。
  const { knownWorkspaceFiles: a, classifiedOutputs: before, ...previous } = prev
  const { knownWorkspaceFiles: b, classifiedOutputs: after, ...current } = next
  return shallow(previous, current) && shallow(a, b) && (before === after || (
    before?.length === after?.length && !!before?.every((file, i) => shallow(file, after?.[i]))
  ))
})

export function ZhiweiThread({
  sessionId,
  activeTurnId,
  messages,
  streaming,
  readOnly,
  hideHistoryReadFailedAlert,
  subagents,
  subagentFallback,
  maxTurnsPaused,
  quotaAlert,
  proposedExperiences,
  usageBreakdown,
  providers,
  providerId,
  switchFor,
  switchPid,
  knownWorkspaceFiles,
  classifiedOutputs,
  turnDeliverablesByMsgIdx,
  onEditResend,
  onSendPrompt,
  onStop,
  onOpenArtifact,
  onDownloadArtifact,
  onNavigate,
  onMarkConfirmStale,
  onConfirmDecided,
  onChangeSwitchPid,
  onStartSwitch,
  onConfirmSwitch,
  onCancelSwitch,
  onInspectSubagent,
  onContinueMaxTurns,
  onSummarizeNow,
  onExperiencePublished,
  onOpenMemoryPanel,
  onOpenModelPicker,
  onOpenModelsPanel,
  onErrorNotice,
}: ZhiweiThreadProps) {
  const memoryWarning = useZhiweiMemoryEvents((s) => s.turnStatusBySession[sessionId]?.warning)
  const runtime = useExternalStoreRuntime<ZhiweiChatMessage>({
    messages,
    isRunning: streaming,
    onNew: async (msg) => {
      const txt = msg.content
        .filter((p) => p.type === 'text')
        .map((p) => p.text)
        .join('\n')
      if (txt.trim()) onSendPrompt(txt)
    },
    onCancel: async () => {
      onStop()
    },
    convertMessage: (m, idx) => ({
      id: `${sessionId || 'new'}-${idx}`,
      role: m.role,
      content: m.text || '',
      metadata: { custom: { index: idx } },
    }),
  })

  const turnParts = useMemo(() => indexTurnPresentation(messages), [messages])
  const lastAssistantIdx = messages.findLastIndex((entry) => entry.role === 'assistant')
  const lastAssistant = messages[lastAssistantIdx]
  const splitMetrics = useMemo(
    () =>
      computeMainSubagentSummary(
        usageBreakdown,
        lastAssistant?.usage,
        lastAssistant?.costUSD,
        lastAssistant
          ? {
              costStatus: lastAssistant.costStatus,
              costIncomplete: lastAssistant.costIncomplete,
              unpricedSteps: lastAssistant.unpricedSteps,
              writeFailedSteps: lastAssistant.writeFailedSteps,
            }
          : undefined,
      ),
    [usageBreakdown, lastAssistant],
  )

  const scrollPinning = useClaudeScrollPinning<HTMLDivElement>()
  const { replyHistory, prompts } = useMemo(() => {
    const prompts: string[] = []
    const groups = new Map<string, number[]>()
    const indexed = new Map<number, { indexes: number[]; position: number }>()
    let prompt = ''
    messages.forEach((msg, index) => {
      if (msg.role === 'user') {
        prompt = msg.text.trim()
        return
      }
      prompts[index] = prompt
      if (prompt && !msg.streaming && (msg.segs?.length ? msg.segs.some((s) => s.trim()) : msg.text.trim())) {
        const indexes = groups.get(prompt) ?? []
        indexed.set(index, { indexes, position: indexes.length })
        indexes.push(index)
        groups.set(prompt, indexes)
      }
    })
    return { replyHistory: indexed, prompts }
  }, [messages])
  const appendDraft = useThreadAction((text: string) => {
    if (readOnly) return
    const draft = useZhiweiStore.getState().draftsById[sessionId] ?? ''
    onEditResend(draft && draft !== text ? `${draft}\n${text}` : text)
  })
  const actions = {
    onOpenArtifact: useThreadAction(onOpenArtifact),
    onNavigate: useThreadAction(onNavigate),
    onChangeSwitchPid: useThreadAction(onChangeSwitchPid),
    onStartSwitch: useThreadAction(onStartSwitch),
    onConfirmSwitch: useThreadAction(onConfirmSwitch),
    onCancelSwitch: useThreadAction(onCancelSwitch),
  }
  // 审批回执异步返回，必须保留提交时的会话和回合闭包。
  const confirmActions = { onMarkConfirmStale, onConfirmDecided }
  const download = useThreadAction((path: string) => onDownloadArtifact?.(path))
  const lastMsgTextLen = messages.length > 0 ? (messages[messages.length - 1]?.text?.length ?? 0) : 0
  const lastMsgToolsLen = messages.length > 0 ? (messages[messages.length - 1]?.tools?.length ?? 0) : 0
  const lastMsgBlocksLen = messages.length > 0 ? (messages[messages.length - 1]?.blocks?.length ?? 0) : 0
  const subagentSig = useMemo(
    () =>
      Object.values(subagents)
        .map((s) => `${s.id}:${s.status}:${s.step ?? 0}:${s.summary?.length ?? 0}`)
        .join('|'),
    [subagents],
  )

  useEffect(() => {
    scrollPinning.onItemAppended()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, messages.length, lastMsgTextLen, lastMsgToolsLen, lastMsgBlocksLen, subagentSig])

  useEffect(() => {
    scrollPinning.scrollToBottom(false)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId])

  return (
    <ZwAssistantProvider runtime={runtime}>
      <ThreadPrimitive.Root
        data-cds="ZhiweiThread"
        className="flex-1 min-h-0 flex flex-col relative overflow-hidden isolate"
      >
        <div className="zw-thread-ambient" aria-hidden="true" />
        <ThreadPrimitive.Viewport
          autoScroll={false}
          scrollToBottomOnInitialize={false}
          scrollToBottomOnRunStart={false}
          scrollToBottomOnThreadSwitch={false}
          {...scrollPinning.containerProps}
          className="flex-1 min-h-0 overflow-y-auto px-6 pt-5 pb-8 cds-scroll-mask-y"
        >
          <div className="max-w-[min(100%,880px)] mx-auto w-full flex flex-col gap-5">
            <ThreadPrimitive.Messages>
              {({ message }) => {
                const idx = Number((message.metadata?.custom as { index?: number } | undefined)?.index ?? -1)
                const m = messages[idx]
                if (!m) return null
                if (m.role === 'user') {
                  return (
                    <div
                      key={`${sessionId}-u-${idx}`}
                      data-turn-index={idx}
                      className="max-w-[min(100%,720px)] mx-auto w-full scroll-mt-14"
                    >
                      <UserRow
                        text={m.text}
                        sessionId={sessionId}
                        onEditResend={readOnly ? undefined : appendDraft}
                        onOpenArtifact={actions.onOpenArtifact}
                      />
                    </div>
                  )
                }
                const group = replyHistory.get(idx)
                return (
                  <div key={`${sessionId}-a-${idx}`} data-reply-index={idx} tabIndex={-1} className="w-full scroll-mt-14">
                    <ZhiweiAssistantMessageBody
                      {...turnParts.get(idx)}
                      m={m}
                      idx={idx}
                      onDraft={appendDraft}
                      history={group && group.indexes.length > 1 ? {
                        position: group.position,
                        total: group.indexes.length,
                        onJump: (delta) => {
                          const index = group.indexes[group.position + delta]
                          const target = scrollPinning.containerRef.current?.querySelector<HTMLElement>(`[data-reply-index="${index}"]`)
                          target?.focus({ preventScroll: true })
                          target?.scrollIntoView({ block: 'start' })
                        },
                      } : undefined}
                      retryUserText={prompts[idx]}
                      isLastAssistant={idx === lastAssistantIdx}
                      sessionId={sessionId}
                      activeTurnId={activeTurnId}
                      streaming={streaming}
                      readOnly={readOnly}
                      hideHistoryReadFailedAlert={hideHistoryReadFailedAlert}
                      subagents={subagents}
                      splitMetrics={idx === lastAssistantIdx ? splitMetrics : undefined}
                      providers={providers}
                      providerId={providerId}
                      switchFor={switchFor}
                      switchPid={switchPid}
                      knownWorkspaceFiles={knownWorkspaceFiles}
                      classifiedOutputs={classifiedOutputs}
                      turnDeliverablesByMsgIdx={turnDeliverablesByMsgIdx}
                      onDownloadArtifact={onDownloadArtifact ? download : undefined}
                      confirmActions={m.confirms.some((cf) => cf.status === 'pending') ? confirmActions : undefined}
                      onOpenMemoryPanel={onOpenMemoryPanel}
                      {...actions}
                    />
                  </div>
                )
              }}
            </ThreadPrimitive.Messages>

            <LiveSubagentGrid
              subagents={subagents}
              subagentFallback={subagentFallback}
              sessionId={sessionId}
              turnId={activeTurnId}
              readOnly={readOnly}
              onInspectSubagent={onInspectSubagent}
              fallbackOnlyWhenIdle
            />

            {maxTurnsPaused?.paused && (
              <MaxTurnsPausedCard
                state={maxTurnsPaused}
                disabled={streaming || Boolean(readOnly)}
                onContinueMaxTurns={onContinueMaxTurns}
                onSummarizeNow={onSummarizeNow}
              />
            )}

            {memoryWarning && <Alert tone="warning" showIcon title={memoryWarning} />}
            {quotaAlert && (
              <QuotaExhaustedBanner
                alert={quotaAlert}
                onSwitchModel={onOpenModelPicker}
                onOpenModels={onOpenModelsPanel}
              />
            )}

            {proposedExperiences.map((exp) => (
              <ExperienceProposalCard
                key={exp.id}
                experience={exp}
                onPublished={onExperiencePublished}
                onEditInMemory={onOpenMemoryPanel}
                onError={onErrorNotice}
              />
            ))}

          </div>
        </ThreadPrimitive.Viewport>

        {(() => {
          const userTurns = messages
            .map((msg, idx) => ({ role: msg.role, idx, text: msg.text }))
            .filter((entry) => entry.role === 'user')
          if (userTurns.length < 2) return null
          return (
            <nav
              aria-label="回合快速定位"
              data-cds="ConversationMap"
              className="hidden xl:flex absolute right-3 top-1/2 -translate-y-1/2 flex-col items-end gap-1.5 z-10"
            >
              {userTurns.map((turn, order) => (
                <button
                  key={`${sessionId}-map-${turn.idx}`}
                  type="button"
                  title={turn.text.slice(0, 48) || `第 ${order + 1} 轮提问`}
                  aria-label={`跳至第 ${order + 1} 轮提问`}
                  onClick={() => {
                    const target = scrollPinning.containerRef.current?.querySelector<HTMLElement>(
                      `[data-turn-index="${turn.idx}"]`,
                    )
                    const reduceMotion =
                      typeof window !== 'undefined' &&
                      window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
                    target?.scrollIntoView({ behavior: reduceMotion ? 'auto' : 'smooth', block: 'start' })
                  }}
                  className="group border-0 bg-transparent px-1 py-1.5 cursor-pointer flex items-center justify-end"
                >
                  <span
                    aria-hidden="true"
                    className={
                      order === userTurns.length - 1
                        ? 'block h-0.5 w-6 origin-right scale-x-[0.67] rounded-full bg-[var(--cds-interact)] transition-transform duration-150 motion-reduce:transition-none group-hover:scale-x-100'
                        : 'block h-0.5 w-6 origin-right scale-x-[0.42] rounded-full bg-[var(--cds-border-strong)] transition-transform duration-150 motion-reduce:transition-none group-hover:scale-x-[0.83] group-hover:bg-[var(--cds-interact)]'
                    }
                  />
                </button>
              ))}
            </nav>
          )
        })()}

        {!scrollPinning.isPinned && (
          <button
            type="button"
            aria-label="滚动至最新消息"
            onClick={() => scrollPinning.scrollToBottom(true)}
            className="cds-popup-glass absolute bottom-3 left-1/2 -translate-x-1/2 z-10 h-7 px-3 rounded-full ring-1 ring-[var(--cds-border-subtle)] text-[var(--cds-text-primary)] border-0 inline-flex items-center gap-1 text-caption cursor-pointer hover:bg-[var(--cds-surface-3)]"
          >
            <ArrowDown size={12} aria-hidden="true" />
            <span>{scrollPinning.unreadCount > 0 ? `有新进展 · 回到最新` : '回到最新'}</span>
          </button>
        )}
      </ThreadPrimitive.Root>
    </ZwAssistantProvider>
  )
}
