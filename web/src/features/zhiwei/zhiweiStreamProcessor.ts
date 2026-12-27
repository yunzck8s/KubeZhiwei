import type { AgentFileEntry, ChatEventData, ContextUsageInfo } from '../../api/ai'
import { parseUserMessageRichContent } from '../../components/ai/ChatMessageBubbles'
import { collectEditedPaths, normalizeWorkspacePath } from '../../components/ai/PanelSections'
import type { OutputFileItem, PanelData, PanelRef } from '../../components/ai/PanelSections'
import type { TimelineToolItem } from '../../components/ai/TurnProcessTimeline'
import {
  applyToolCallResultToMessage,
  applyTurnStartToMessages,
  collectSessionConnectors,
  isDeniedToolPreview,
  settleConfirmInMessage,
  sortAndAnnotateOutputFiles,
} from '../../lib/aiInspectorModel'
import { playSfx } from '../../lib/audio'
import { publishSyncEvent } from '../../lib/broadcast'
import { effortLabel } from '../../lib/effortLevels'
import { receiveMemorySaved } from './useZhiweiMemorySync'
import { resolveMemoryTurn } from './useSessionMemoryPolicy'
import type { MemoryRecalledEventPayload } from '../../api/aiMemory.ts'
import { useZhiweiMemoryEvents } from '../../stores/useZhiweiMemoryEvents.ts'
import { useZhiweiPromptSuggestions } from '../../stores/useZhiweiPromptSuggestions.ts'
import {
  appendTextToBlocks,
  appendThinkingToBlocks,
  appendToolIdToBlocks,
  effectiveToolsOf,
  settleThinking,
  settleTurnEnd,
} from '../../lib/sessionListModel'
import { NEW_SESSION_ID, useZhiweiStore } from '../../stores/useZhiweiStore'
import { applyCostSnapshot, settleTodosOnTurnEnd } from '../../stores/zhiweiLifecycleModel'
import type { SessionRuntimeState, ZhiweiChatMessage } from '../../stores/useZhiweiStore'
import { isTurnIdConflict, normalizeTurnId, stripRejectedOptimisticTurn } from './zhiweiTurnGuard'

const TASK_LIST_TOOLS = ['TodoWrite', 'TaskCreate', 'TaskUpdate', 'TaskList', 'TaskGet']
const ARTIFACT_TOOLS = ['Write', 'Edit', 'MultiEdit', 'NotebookEdit']
const READ_TOOLS = ['Read', 'NotebookRead']

export const toolShortName = (name: string) => name.replace(/^mcp__(kubea|kubernetes)__/, '')
export const isTaskTool = (name: string) => TASK_LIST_TOOLS.includes(toolShortName(name))

function wsRelPath(input: unknown): string {
  const inp = input as { file_path?: string; notebook_path?: string; path?: string } | null | undefined
  return normalizeWorkspacePath(inp?.file_path ?? inp?.notebook_path ?? inp?.path ?? '')
}

function artifactPathOf(name: string, input: unknown): string {
  const short = toolShortName(name)
  if (!ARTIFACT_TOOLS.includes(short)) return ''
  const edited = collectEditedPaths([{ name: short, input }])
  return edited[0] ?? wsRelPath(input)
}

function breakSeg(m: ZhiweiChatMessage, at = Date.now()): ZhiweiChatMessage {
  let next: ZhiweiChatMessage = { ...settleThinking(m, at), writingSince: undefined }
  const think = next.thinking
  if (think && !think.endsWith('\n\n')) next = { ...next, thinking: think.replace(/\n*$/, '') + '\n\n' }
  const segs = next.segs ?? []
  if (segs.length > 0 && segs[segs.length - 1] === '') return next
  return { ...next, segs: [...segs, ''] }
}

export interface SessionBuffers {
  delta: string
  think: string
  child: Record<string, string>
  flushScheduled: boolean
  turnStartedLocally: boolean
  turnHasDenial: boolean
  lastUserMsg: string
  artifactWrites: Record<string, string>
  succeededWritePaths: Record<string, true>
  bashTools: Record<string, true>
  pendingHostExecTier0AutoApproved: Record<string, true>
  pendingSendSnapshot?: {
    draftText: string
    userMsgText: string
    onRestore?: () => void
  }
  rejectedTurnInProgress?: boolean
}

export function emptyBuffers(): SessionBuffers {
  return {
    delta: '',
    think: '',
    child: {},
    flushScheduled: false,
    turnStartedLocally: false,
    turnHasDenial: false,
    lastUserMsg: '',
    artifactWrites: {},
    succeededWritePaths: {},
    bashTools: {},
    pendingHostExecTier0AutoApproved: {},
  }
}

function clearFailedArtifactWrite(sid: string, b: SessionBuffers, tid: string): void {
  if (!tid || !b.artifactWrites[tid]) return
  const rel = b.artifactWrites[tid]
  delete b.artifactWrites[tid]
  useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => ({
    ...prev,
    // Write 失败时文件可能根本不存在：保留缓冲并标记 failed，预览提示未落盘且不读盘。
    // Edit 类失败时原文件仍在：清掉缓冲，预览回读一次磁盘上的真实内容。
    liveWrite: prev.liveWrite && normalizeWorkspacePath(prev.liveWrite.path) === rel
      ? prev.liveWrite.toolName === 'Write' ? { ...prev.liveWrite, streaming: false, failed: true } : null
      : prev.liveWrite,
    turnWritePaths: b.succeededWritePaths[rel]
      ? prev.turnWritePaths
      : prev.turnWritePaths.filter((p) => p !== rel),
  }))
}

export function flushSessionDeltaBuffer(sid: string, b: SessionBuffers): void {
  const main = b.delta
  const think = b.think
  const child = b.child
  if (!main && !think && Object.keys(child).length === 0) return
  b.delta = ''
  b.think = ''
  b.child = {}

  useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => {
    if (prev.messages.length === 0) return prev
    const last = prev.messages[prev.messages.length - 1]
    let next = last
    const now = Date.now()
    if (think) {
      next = {
        ...next,
        thinking: (next.thinking ?? '') + think,
        blocks: appendThinkingToBlocks(next.blocks ?? [], think, next.thinkingSince ?? now),
      }
    }
    if (main) {
      next = settleThinking(next, now)
      const segs = next.segs && next.segs.length > 0 ? [...next.segs] : ['']
      segs[segs.length - 1] += main
      next = {
        ...next,
        segs,
        text: next.text + main,
        blocks: appendTextToBlocks(next.blocks ?? [], main, now),
      }
    }
    for (const [pid, t] of Object.entries(child)) {
      if (!t) continue
      next = {
        ...next,
        tools: next.tools.map((tool) =>
          tool.id === pid ? { ...tool, childText: (tool.childText ?? '') + t } : tool,
        ),
      }
    }
    return { ...prev, messages: [...prev.messages.slice(0, -1), next] }
  })
}

export function applyConfirmSideEffectsOnBuf(
  sid: string,
  b: SessionBuffers,
  tid: string,
  decision: 'allow' | 'allow_always' | 'deny' | 'timeout',
): void {
  if (decision === 'deny' || decision === 'timeout') {
    b.turnHasDenial = true
    clearFailedArtifactWrite(sid, b, tid)
  }
}

export interface StreamEventProcessorDeps {
  buffersMap: Map<string, SessionBuffers>
  getBuf: (sid: string) => SessionBuffers
  scheduleFlush: (sid: string) => void
  onLoadSessions: () => void
  onUpdateSessionTitle: (sid: string, title: string) => void
  onEffortNote: (note: string) => void
  onBumpArtifactNonce: (sid: string) => void
  onTurnRejected?: (sid: string, msg: string) => void
  onIncompleteReplay?: (sid: string, turnId: string) => void
}

export function processZhiweiSseEvent(
  initialSidRef: { current: string },
  rawEvent: string,
  data: ChatEventData,
  ts: number | undefined,
  deps: StreamEventProcessorDeps,
): void {
  let sid = initialSidRef.current
  const at = ts ?? Date.now()
  const b = deps.getBuf(sid)
  const store = useZhiweiStore.getState()
  const event = rawEvent === 'error' && data.code === 'aborted' ? 'stopped' : rawEvent

  const terminalCost = (m: ZhiweiChatMessage) => {
    const terminal = applyCostSnapshot(m, { ...data, usage: data.usage ?? undefined }, false)
    const known = store.sessionsById[sid]?.reconciledCosts?.[data.turn_id ?? m.turnId ?? '']
    return known ? applyCostSnapshot(terminal, known) : terminal
  }

  const updateLast = (fn: (m: ZhiweiChatMessage) => ZhiweiChatMessage) => {
    useZhiweiStore.getState().updateSessionRuntime(sid, (prev) => {
      if (prev.messages.length === 0) return prev
      const last = prev.messages[prev.messages.length - 1]
      const next = fn(last)
      // 首字时间等元数据只变一次。后续增量由缓冲区统一提交。
      if (next === last) return prev
      return {
        ...prev,
        messages: [...prev.messages.slice(0, -1), next],
      }
    })
  }

  switch (event) {
    case 'turn_start': {
      const wasLocallyStarted = b.turnStartedLocally
      const normTid = normalizeTurnId(data.turn_id)
      const attaching = store.sessionsById[sid]
      if (attaching?.awaitingAttach && (!normTid || isTurnIdConflict(attaching.activeTurnId, normTid))) {
        attaching.abortFn?.()
        store.updateSessionRuntime(sid, (prev) => ({
          ...prev, activeTurnId: null, abortFn: null, streaming: false, turnOrigin: null,
          needsTakeover: true, awaitingAttach: false,
        }))
        break
      }
      store.applySessionLifecycleEvent(sid, event, data, at, { locallyStarted: wasLocallyStarted })
      const prevRt = store.sessionsById[sid]
      const lastMsgTurnId = prevRt?.messages.findLast((m) => m.role === 'assistant')?.turnId
      const lastClosed = prevRt?.lastClosedTurnId
      const prevTurnId =
        (lastMsgTurnId && lastMsgTurnId !== normTid ? lastMsgTurnId : undefined) ??
        (lastClosed && lastClosed !== normTid ? lastClosed : undefined)
      useZhiweiPromptSuggestions.getState().invalidateSession(sid, prevTurnId, normTid ?? undefined)
      if (wasLocallyStarted) {
        b.turnStartedLocally = false
        b.pendingSendSnapshot = undefined
        b.pendingHostExecTier0AutoApproved = {}
        if (normTid) {
          store.updateSessionRuntime(sid, (prev) => ({
            ...prev,
            messages: prev.messages.map((m, i) => i === prev.messages.length - 1 ||
              (m.role === 'user' && i === prev.messages.length - 2) ? { ...m, turnId: normTid } : m),
          }))
        }
        break
      }
      b.delta = ''
      b.think = ''
      b.child = {}
      b.turnHasDenial = false
      b.artifactWrites = {}
      b.succeededWritePaths = {}
      b.pendingHostExecTier0AutoApproved = {}
      store.updateSessionRuntime(sid, (prev) => ({
        ...prev,
        todos: [],
        todoSource: null,
        todoTurnId: normTid,
        messages: applyTurnStartToMessages(
          prev.messages,
          data.message ?? '',
          at,
          (text) => ({ role: 'user', text, tools: [], confirms: [], turnId: normTid ?? undefined }),
          (startedAt) => ({
            role: 'assistant',
            text: '',
            tools: [],
            confirms: [],
            blocks: [],
            streaming: true,
            startedAt,
            ...(normTid ? { turnId: normTid } : {}),
          }),
          normTid,
        ),
      }))
      break
    }

    case 'buffer_overflow':
      updateLast((m) => ({ ...m, replayTruncated: true }))
      break

    case 'resolved':
      if (data.session_id && sid === NEW_SESSION_ID && data.session_id !== NEW_SESSION_ID) {
        const realId = data.session_id
        deps.buffersMap.set(realId, b)
        deps.buffersMap.delete(NEW_SESSION_ID)
        initialSidRef.current = realId
        sid = realId
        store.promoteNewSession(realId)
        useZhiweiMemoryEvents.getState().migrateSessionKey(NEW_SESSION_ID, realId)
        useZhiweiPromptSuggestions.getState().migrateSessionKey(NEW_SESSION_ID, realId)
        deps.onLoadSessions()
      }
      if (data.session_id === sid) resolveMemoryTurn(sid, data)
      if (data.effort_note) deps.onEffortNote(data.effort_note)
      if (data.model || data.effort) {
        updateLast((m) => ({
          ...m,
          meta: [data.model, data.effort && effortLabel(data.effort)].filter(Boolean).join(' · '),
        }))
      }
      break

    case 'model_binding_committed':
      store.applySessionLifecycleEvent(sid, event, data, at)
      break

    case 'title_updated':
      if (data.session_id && data.title) {
        deps.onUpdateSessionTitle(data.session_id, data.title)
        publishSyncEvent({ type: 'ai_session_updated', sessionId: data.session_id })
      }
      break

    case 'message_delta':
      if (data.parent_id) {
        b.child[data.parent_id] = (b.child[data.parent_id] ?? '') + (data.text ?? '')
      } else {
        if (b.think) flushSessionDeltaBuffer(sid, b)
        b.delta += data.text ?? ''
        updateLast((m) => {
          const settled = settleThinking(m, at)
          const firstDeltaAt = settled.firstDeltaAt ?? at
          return settled.writingSince && settled.firstDeltaAt
            ? settled
            : { ...settled, writingSince: settled.writingSince ?? at, firstDeltaAt }
        })
      }
      deps.scheduleFlush(sid)
      break

    case 'thinking_delta':
      if (!data.parent_id) {
        if (b.delta) flushSessionDeltaBuffer(sid, b)
        b.think += data.text ?? ''
        updateLast((m) =>
          m.thinkingSince && m.firstDeltaAt
            ? m
            : { ...m, thinkingSince: m.thinkingSince ?? at, firstDeltaAt: m.firstDeltaAt ?? at },
        )
        deps.scheduleFlush(sid)
      }
      break

    case 'context_usage': {
      const ctx: ContextUsageInfo = {
        input_tokens: data.input_tokens,
        output_tokens: data.output_tokens,
        cache_read_input_tokens: data.cache_read_input_tokens,
        cache_creation_input_tokens: data.cache_creation_input_tokens,
        total_context_tokens: data.total_context_tokens,
        context_window: data.context_window,
        auto_compact_threshold: data.auto_compact_threshold,
        percentage: data.percentage,
        source: data.source,
        categories: data.categories,
      }
      updateLast((m) => ({ ...m, contextUsage: ctx }))
      break
    }

    case 'tool_input_delta': {
      const rel = normalizeWorkspacePath(data.file_path ?? '')
      const short = toolShortName(data.name ?? 'Write')
      if (rel && !rel.startsWith('uploads/') && ARTIFACT_TOOLS.includes(short)) {
        if (data.tool_use_id) b.artifactWrites[data.tool_use_id] = rel
        store.updateSessionRuntime(sid, (prev) => ({
          ...prev,
          turnWritePaths: prev.turnWritePaths.includes(rel) ? prev.turnWritePaths : [...prev.turnWritePaths, rel],
          liveWrite: {
            path: rel,
            toolName: short,
            content: data.content,
            oldString: data.old_string,
            newString: data.new_string,
            streaming: true,
          },
        }))
      }
      break
    }

    case 'tool_call_start': {
      flushSessionDeltaBuffer(sid, b)
      const rel = artifactPathOf(data.name ?? '', data.input)
      if (rel && !rel.startsWith('uploads/')) {
        if (data.id) b.artifactWrites[data.id] = rel
        const inp = data.input as {
          content?: string
          new_source?: string
          old_string?: string
          new_string?: string
          edits?: Array<{ old_string?: string; new_string?: string }>
        } | null | undefined
        const contentVal =
          typeof inp?.content === 'string'
            ? inp.content
            : typeof inp?.new_source === 'string'
              ? inp.new_source
              : undefined
        const oldStringVal =
          typeof inp?.old_string === 'string'
            ? inp.old_string
            : Array.isArray(inp?.edits) && inp.edits.length > 0
              ? inp.edits.map((e) => e.old_string ?? '').join('\n\n---\n\n')
              : undefined
        const newStringVal =
          typeof inp?.new_string === 'string'
            ? inp.new_string
            : Array.isArray(inp?.edits) && inp.edits.length > 0
              ? inp.edits.map((e) => e.new_string ?? '').join('\n\n---\n\n')
              : undefined
        store.updateSessionRuntime(sid, (prev) => ({
          ...prev,
          turnWritePaths: prev.turnWritePaths.includes(rel) ? prev.turnWritePaths : [...prev.turnWritePaths, rel],
          ...(contentVal !== undefined || newStringVal !== undefined
            ? {
                liveWrite: {
                  path: rel,
                  toolName: toolShortName(data.name ?? 'Write'),
                  content: contentVal,
                  oldString: oldStringVal,
                  newString: newStringVal,
                  streaming: true,
                },
              }
            : {}),
        }))
      }
      if (data.id && toolShortName(data.name ?? '') === 'Bash') b.bashTools[data.id] = true
      updateLast((m) => {
        const tid = data.id ?? ''
        const tier0Auto = Boolean(tid && b.pendingHostExecTier0AutoApproved[tid])
        if (tier0Auto) delete b.pendingHostExecTier0AutoApproved[tid]
        if (tid && (m.confirms.some((c) => c.tool_use_id === tid) || m.tools.some((t) => t.id === tid))) {
          const br = breakSeg(m, at)
          return tier0Auto
            ? {
                ...br,
                tools: br.tools.map((t) => (t.id === tid ? { ...t, hostExecTier0AutoApproved: true } : t)),
              }
            : br
        }
        const tool: TimelineToolItem = {
          id: tid,
          name: data.name ?? '',
          input: data.input,
          status: 'running',
          startedAt: at,
          parentId: data.parent_id ?? null,
          subagentType: data.subagent_type,
          description: data.description,
          ...(tier0Auto ? { hostExecTier0AutoApproved: true } : {}),
        }
        if (tool.parentId) return { ...m, tools: [...m.tools, tool] }
        const br = breakSeg(m, at)
        return {
          ...br,
          tools: [...br.tools, tool],
          blocks: appendToolIdToBlocks(br.blocks ?? [], tid, at),
        }
      })
      break
    }

    case 'host_exec_tier0_auto_approved': {
      const tid = data.tool_use_id ?? data.id ?? ''
      if (!tid) break
      const lastMsg = useZhiweiStore.getState().sessionsById[sid]?.messages.at(-1)
      if (lastMsg?.tools.some((t) => t.id === tid)) {
        updateLast((m) => ({
          ...m,
          tools: m.tools.map((t) => (t.id === tid ? { ...t, hostExecTier0AutoApproved: true } : t)),
        }))
      } else {
        b.pendingHostExecTier0AutoApproved[tid] = true
      }
      break
    }

    case 'tool_call_result': {
      flushSessionDeltaBuffer(sid, b)
      const tid = data.tool_use_id ?? ''
      if (!data.is_error) b.turnHasDenial = false
      else if (isDeniedToolPreview(data.preview)) b.turnHasDenial = true

      let shouldRefreshTree = false
      if (tid && b.artifactWrites[tid]) {
        if (data.is_error) {
          clearFailedArtifactWrite(sid, b, tid)
        } else {
          const rel = b.artifactWrites[tid]
          delete b.artifactWrites[tid]
          b.succeededWritePaths[rel] = true
          store.updateSessionRuntime(sid, (prev) => ({
            ...prev,
            liveWrite: prev.liveWrite ? { ...prev.liveWrite, streaming: false } : null,
            turnWritePaths: prev.turnWritePaths.includes(rel) ? prev.turnWritePaths : [...prev.turnWritePaths, rel],
          }))
          shouldRefreshTree = true
        }
      }
      if (tid && b.bashTools[tid]) {
        delete b.bashTools[tid]
        shouldRefreshTree = true
      }
      if (shouldRefreshTree) deps.onBumpArtifactNonce(sid)
      updateLast((m) => applyToolCallResultToMessage(m, data, Date.now()))
      break
    }

    case 'tool_confirm_request': {
      flushSessionDeltaBuffer(sid, b)
      const incomingTurnId = normalizeTurnId(data.turn_id)
      const activeTurnId = store.sessionsById[sid]?.activeTurnId ?? null
      if (isTurnIdConflict(activeTurnId, incomingTurnId)) break
      const stampedTurnId = incomingTurnId ?? activeTurnId ?? undefined
      playSfx('tool_approval_needed')
      const tid = data.tool_use_id ?? ''
      updateLast((m) => {
        const br = breakSeg(m, at)
        return {
          ...br,
          tools: br.tools.filter((t) => t.id !== tid),
          blocks: appendToolIdToBlocks(br.blocks ?? [], tid, at),
          confirms: br.confirms.some((c) => c.tool_use_id === tid && (!stampedTurnId || !c.turnId || c.turnId === stampedTurnId))
            ? br.confirms
            : [
                ...br.confirms,
                {
                  tool_use_id: tid,
                  ...(stampedTurnId ? { turnId: stampedTurnId } : {}),
                  name: data.name ?? '',
                  input: data.input,
                  status: 'pending',
                  startedAt: at,
                  timeoutMs: data.timeout_ms,
                  singleApprovalOnly: data.single_approval_only,
                  riskWarning: data.risk_warning,
                  ...(data.shell_inspection ? { shellInspection: data.shell_inspection } : {}),
                  ...(data.grayzone_reason?.trim() ? { grayzoneReason: data.grayzone_reason.trim() } : {}),
                },
              ],
        }
      })
      break
    }

    case 'tool_confirm_resolved': {
      flushSessionDeltaBuffer(sid, b)
      const incomingTurnId = normalizeTurnId(data.turn_id)
      if (isTurnIdConflict(store.sessionsById[sid]?.activeTurnId, incomingTurnId)) break
      const decision = data.decision as 'allow' | 'allow_always' | 'deny' | 'timeout' | undefined
      if (!decision) break
      const tid = data.tool_use_id ?? ''
      applyConfirmSideEffectsOnBuf(sid, b, tid, decision)
      store.updateSessionRuntime(sid, (prev) => ({
        ...prev,
        messages: prev.messages.map((m) =>
          settleConfirmInMessage(m, tid, decision, at, data.reason, data.answers, incomingTurnId),
        ),
      }))
      publishSyncEvent({ type: 'ai_confirm_resolved', sessionId: sid, confirmId: tid })
      break
    }

    case 'tool_permission_denied': {
      flushSessionDeltaBuffer(sid, b)
      b.turnHasDenial = true
      const tid = data.tool_use_id ?? ''
      clearFailedArtifactWrite(sid, b, tid)
      updateLast((m) => {
        const matched = m.confirms.find((c) => c.tool_use_id === tid)
        if (matched) {
          const reasonText = data.reason || '已自动拒绝'
          const mergedTool: TimelineToolItem = {
            id: matched.tool_use_id,
            name: matched.name,
            input: matched.input,
            status: 'denied',
            startedAt: matched.startedAt,
            preview: reasonText,
            deniedReason: reasonText,
          }
          return {
            ...m,
            confirms: m.confirms.filter((c) => c.tool_use_id !== tid),
            tools: m.tools.some((t) => t.id === tid)
              ? m.tools.map((t) => (t.id === tid ? { ...t, ...mergedTool } : t))
              : [...m.tools, mergedTool],
          }
        }
        if (m.tools.some((t) => t.id === tid)) {
          return {
            ...m,
            tools: m.tools.map((t) =>
              t.id === tid ? { ...t, status: 'denied', deniedReason: data.reason ?? '' } : t,
            ),
          }
        }
        const br = breakSeg(m, at)
        return {
          ...br,
          blocks: appendToolIdToBlocks(br.blocks ?? [], tid, at),
          tools: [
            ...br.tools,
            {
              id: tid,
              name: data.tool_name ?? '',
              input: undefined,
              status: 'denied',
              deniedReason: data.reason ?? '',
            },
          ],
        }
      })
      break
    }

    case 'queue_update': {
      const turnId = store.sessionsById[sid]?.activeTurnId
      if (isTurnIdConflict(turnId, data.turn_id)) break
      store.applySessionLifecycleEvent(sid, event, data, at)
      const text = data.consumed
      if (!turnId || data.turn_id !== turnId || typeof text !== 'string' || !text.trim()) break
      // 消费事件是消息边界。入队快照、清空队列或重复文本都不能用来推断已消费。
      flushSessionDeltaBuffer(sid, b)
      store.updateSessionRuntime(sid, (prev) => {
        const last = prev.messages.at(-1)
        if (!last?.streaming || last.role !== 'assistant' || last.turnId !== turnId) return prev
        const messages = prev.messages.slice(0, -1)
        if (last.text || last.thinking || last.tools.length || last.confirms.length) {
          messages.push({ ...settleTurnEnd(last, at), replayTruncated: undefined })
        }
        messages.push(
          { role: 'user', turnId, text, tools: [], confirms: [] },
          {
            role: 'assistant', turnId, text: '', tools: [], confirms: [], blocks: [],
            streaming: true, startedAt: last.startedAt, meta: last.meta, replayTruncated: last.replayTruncated,
          },
        )
        return { ...prev, messages }
      })
      break
    }
    case 'memory_recalled': {
      const raw = data as ChatEventData & Partial<MemoryRecalledEventPayload>
      const payload = data.memory_recalled ?? raw
      const recSid = payload.session_id || sid
      const recTid = payload.turn_id || store.sessionsById[sid]?.activeTurnId || ''
      if (recSid && recTid && Array.isArray(payload.items)) {
        useZhiweiMemoryEvents.getState().setTurnRecalls(recSid, recTid, payload.items)
      }
      break
    }

    case 'memory_saved': {
      receiveMemorySaved(data, sid, store.sessionsById[sid]?.activeTurnId)
      break
    }

    case 'todo_update':
    case 'subagent_start':
    case 'subagent_progress':
    case 'subagent_done':
    case 'subagent_fallback':
    case 'step_usage':
    case 'experience_proposed':
      store.applySessionLifecycleEvent(sid, event, data, at)
      break

    case 'max_turns_paused':
    case 'quota_exhausted':
      if (isTurnIdConflict(store.sessionsById[sid]?.activeTurnId, data.turn_id)) break
      flushSessionDeltaBuffer(sid, b)
      store.applySessionLifecycleEvent(sid, event, data, at)
      updateLast((m) => {
        const turnId = normalizeTurnId(data.turn_id) ?? m.turnId
        return { ...terminalCost(settleTurnEnd(m, at)), interruption: event, ...(turnId ? { turnId } : {}) }
      })
      break

    case 'done': {
      if (isTurnIdConflict(store.sessionsById[sid]?.activeTurnId, data.turn_id)) break
      flushSessionDeltaBuffer(sid, b)
      store.applySessionLifecycleEvent(sid, 'done', data, at)
      store.updateSessionRuntime(sid, (prev) => ({
        ...prev,
        todos: settleTodosOnTurnEnd(prev.todos, prev.todoSource, 'done', b.turnHasDenial),
        messages:
          prev.messages.length === 0
            ? prev.messages
            : [
                ...prev.messages.slice(0, -1),
                (() => {
                  const settled = settleTurnEnd(prev.messages[prev.messages.length - 1], at)
                  const turnId = normalizeTurnId(data.turn_id) ?? settled.turnId
                  const fallbackTtft =
                    settled.firstDeltaAt && settled.startedAt
                      ? Math.max(0, settled.firstDeltaAt - settled.startedAt)
                      : undefined
                  return {
                    ...terminalCost(settled),
                    ...(settled.replayTruncated ? {
                      error: { code: 'stream_error', message: '回放不完整，尚未确认本轮结果。' },
                    } : {}),
                    ...(turnId ? { turnId } : {}),
                    durationMs: data.duration_ms,
                    durationApiMs: data.duration_api_ms,
                    ttftMs: data.ttft_ms ?? fallbackTtft,
                    decodeDurationMs: data.decode_duration_ms,
                    tokensPerSec: data.tokens_per_sec,
                    contextUsage: data.context_usage ?? settled.contextUsage,
                  }
                })(),
              ],
      }))
      const final = useZhiweiStore.getState().sessionsById[sid].messages.at(-1)
      if (final?.replayTruncated && final.turnId) deps.onIncompleteReplay?.(sid, final.turnId)
      deps.onBumpArtifactNonce(sid)
      playSfx('task_complete')
      publishSyncEvent({ type: 'ai_session_updated', sessionId: sid })
      deps.onLoadSessions()
      break
    }

    case 'stopped':
      if (isTurnIdConflict(store.sessionsById[sid]?.activeTurnId, data.turn_id)) break
      flushSessionDeltaBuffer(sid, b)
      store.applySessionLifecycleEvent(sid, 'stopped', data, at)
      store.updateSessionRuntime(sid, (prev) => ({
        ...prev,
        todos: settleTodosOnTurnEnd(prev.todos, prev.todoSource, 'stopped'),
        messages:
          prev.messages.length === 0
            ? prev.messages
            : [
                ...prev.messages.slice(0, -1),
                (() => {
                  const settled = settleTurnEnd(prev.messages[prev.messages.length - 1], at, '会话已停止，操作已取消')
                  const turnId = normalizeTurnId(data.turn_id) ?? settled.turnId
                  return { ...terminalCost(settled), interruption: 'stopped' as const, ...(turnId ? { turnId } : {}) }
                })(),
              ],
      }))
      break

    case 'error':
      if (data.code === 'network') break // transport EOF is handled by onEnd
      // readSse also maps POST 404 to no_live_turn. Only an attach can recover from history.
      if (data.code === 'no_live_turn' && store.sessionsById[sid]?.turnOrigin === 'attached') {
        const rt = store.sessionsById[sid]
        const turnId = normalizeTurnId(rt.activeTurnId)
        if (isTurnIdConflict(turnId, data.turn_id)) break
        flushSessionDeltaBuffer(sid, b)
        store.applySessionLifecycleEvent(sid, 'error', data, at)
        const last = useZhiweiStore.getState().sessionsById[sid].messages.at(-1)
        const hasFragment = last?.role === 'assistant' && last.streaming
        if (hasFragment && isTurnIdConflict(turnId, last.turnId)) break
        // 首帧前 EOF 时没有本地助手消息，追加独立占位，不能覆盖上一轮的回复。
        if (!hasFragment && (!turnId || rt.messages.some((m) => m.role === 'assistant' && m.turnId === turnId))) break
        const message: ZhiweiChatMessage = hasFragment
          ? settleTurnEnd(last, at)
          : { role: 'assistant', turnId: turnId ?? undefined, text: '', tools: [], confirms: [], streaming: false }
        const error = { code: 'stream_error', message: '连接已中断，尚未确认本轮结果。' }
        store.updateSessionRuntime(sid, (prev) => ({
          ...prev,
          liveWrite: prev.liveWrite ? { ...prev.liveWrite, streaming: false } : null,
          todos: settleTodosOnTurnEnd(prev.todos, prev.todoSource, 'error'),
          messages: [...(hasFragment ? prev.messages.slice(0, -1) : prev.messages), { ...message, error }],
        }))
        if (turnId && normalizeTurnId(message.turnId) === turnId) deps.onIncompleteReplay?.(sid, turnId)
        break
      }
      if (
        data.code === 'turn_in_progress' &&
        (b.pendingSendSnapshot || b.turnStartedLocally || store.sessionsById[sid]?.awaitingLocalTurnStart)
      ) {
        const snap = b.pendingSendSnapshot
        const restoreDraft = snap?.draftText || b.lastUserMsg
        const expectedUserText = snap?.userMsgText || b.lastUserMsg
        b.pendingSendSnapshot = undefined
        b.turnStartedLocally = false
        b.rejectedTurnInProgress = true
        b.delta = ''
        b.think = ''
        b.child = {}
        store.releaseStreamSubscription(sid)
        store.updateSessionRuntime(sid, (prev) => ({
          ...prev,
          streaming: false,
          abortFn: null,
          activeTurnId: null,
          awaitingLocalTurnStart: false,
          turnOrigin: null,
          needsTakeover: true,
          awaitingAttach: false,
          messages: stripRejectedOptimisticTurn(prev.messages, expectedUserText),
        }))
        if (restoreDraft && !(useZhiweiStore.getState().draftsById[sid] ?? '')) {
          store.setSessionDraftInput(sid, restoreDraft)
        }
        snap?.onRestore?.()
        deps.onTurnRejected?.(sid, data.message ?? '该会话已有回合正在运行，草稿与待传附件已保留')
        break
      }
      if (isTurnIdConflict(store.sessionsById[sid]?.activeTurnId, data.turn_id)) break
      flushSessionDeltaBuffer(sid, b)
      store.applySessionLifecycleEvent(sid, 'error', data, at)
      store.updateSessionRuntime(sid, (prev) => ({
        ...prev,
        todos: settleTodosOnTurnEnd(prev.todos, prev.todoSource, 'error'),
        messages:
          prev.messages.length === 0
            ? prev.messages
            : [
                ...prev.messages.slice(0, -1),
                (() => {
                  const settled = settleTurnEnd(
                    prev.messages[prev.messages.length - 1],
                    at,
                    '回合异常中断，操作已取消',
                  )
                  const turnId = normalizeTurnId(data.turn_id) ?? settled.turnId
                  return {
                    ...terminalCost(settled),
                    ...(turnId ? { turnId } : {}),
                    error: { code: data.code ?? 'internal', message: data.message ?? '未知错误' },
                  }
                })(),
              ],
      }))
      playSfx('disconnected')
      break
  }
}

export function buildSessionPanelData(
  rt: SessionRuntimeState | undefined,
  diskEntries: AgentFileEntry[],
  attachedPaths: string[],
): PanelData {
  const msgs = rt?.messages ?? []
  const todos = rt?.todos ?? []
  const streaming = Boolean(rt?.streaming)
  const liveWrite = rt?.liveWrite ?? null

  const reversedAssistants = msgs.toReversed().filter((m) => m.role === 'assistant')
  const last = reversedAssistants[0]
  const lastWithTools = reversedAssistants.find((m) => effectiveToolsOf(m).length > 0)
  const refMap = new Map<string, PanelRef>()
  const toolNames: string[] = []
  const activatedSkills: string[] = []

  for (const pth of attachedPaths) refMap.set(pth, { path: pth, kind: '附件', clickable: true })
  const diskByPath = new Map<string, AgentFileEntry>()
  for (const e of diskEntries) {
    const rel = normalizeWorkspacePath(e.name)
    if (rel) diskByPath.set(rel, e)
  }

  const outputsMap = new Map<string, OutputFileItem>()
  if (liveWrite?.path && liveWrite.streaming) {
    const rel = normalizeWorkspacePath(liveWrite.path)
    if (rel && !rel.startsWith('uploads/')) {
      const liveContent = liveWrite.content ?? liveWrite.newString
      const disk = diskByPath.get(rel)
      outputsMap.set(rel, {
        path: rel,
        size: disk?.size,
        mtime: disk?.mtime,
        streaming: true,
        lineCount: liveContent ? liveContent.split('\n').length : undefined,
      })
    }
  }

  for (const m of msgs) {
    if (m.role === 'user') {
      const rich = parseUserMessageRichContent(m.text)
      activatedSkills.push(...rich.skills)
      for (const up of rich.uploadedFiles) {
        const rel = normalizeWorkspacePath(up) || up
        if (rel && !refMap.has(rel)) refMap.set(rel, { path: rel, kind: '附件', clickable: true })
      }
      continue
    }
    for (const t of effectiveToolsOf(m)) {
      if (t.status === 'error' || t.status === 'denied') continue
      toolNames.push(t.name)
      const short = toolShortName(t.name)
      if (ARTIFACT_TOOLS.includes(short)) {
        for (const w of collectEditedPaths([{ name: short, input: t.input }])) {
          if (w && !w.startsWith('uploads/')) {
            const disk = diskByPath.get(w)
            const prev = outputsMap.get(w)
            outputsMap.set(w, {
              path: w,
              size: disk?.size ?? prev?.size,
              mtime: disk?.mtime ?? prev?.mtime,
              streaming: prev?.streaming,
              lineCount: prev?.lineCount,
            })
          }
        }
      } else if (READ_TOOLS.includes(short)) {
        const r = wsRelPath(t.input)
        if (r && !refMap.has(r) && !outputsMap.has(r)) {
          refMap.set(r, { path: r, kind: '读取', clickable: true })
        }
      }
    }
  }

  for (const df of diskEntries) {
    const rel = normalizeWorkspacePath(df.name)
    if (rel && !rel.startsWith('uploads/') && !outputsMap.has(rel)) {
      outputsMap.set(rel, { path: rel, size: df.size, mtime: df.mtime })
    }
  }

  const latestTurnPaths = new Set<string>()
  if (liveWrite?.path && liveWrite.streaming) {
    const rel = normalizeWorkspacePath(liveWrite.path)
    if (rel && !rel.startsWith('uploads/')) latestTurnPaths.add(rel)
  }
  if (last) {
    for (const t of effectiveToolsOf(last)) {
      if (t.status === 'error' || t.status === 'denied') continue
      const short = toolShortName(t.name)
      if (!ARTIFACT_TOOLS.includes(short)) continue
      for (const w of collectEditedPaths([{ name: short, input: t.input }])) {
        if (w && !w.startsWith('uploads/')) latestTurnPaths.add(w)
      }
    }
  }
  for (const p of rt?.turnWritePaths ?? []) {
    const rel = normalizeWorkspacePath(p)
    if (rel && !rel.startsWith('uploads/')) latestTurnPaths.add(rel)
  }

  const timelineSource = last && effectiveToolsOf(last).length > 0 ? last : lastWithTools
  return {
    todos,
    timeline: timelineSource ? effectiveToolsOf(timelineSource) : [],
    streaming,
    outputs: sortAndAnnotateOutputFiles([...outputsMap.values()], latestTurnPaths),
    connectors: collectSessionConnectors(toolNames, activatedSkills),
    refs: [...refMap.values()],
  }
}
