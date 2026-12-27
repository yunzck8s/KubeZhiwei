import type { AiSessionMessage } from '../api/ai.ts'
import type { ChatTurnMsg } from './sessionListModel.ts'

export function isConfirmedHistoryAnswer(reply?: AiSessionMessage): boolean {
  return reply?.role === 'assistant' && reply.stop_reason === 'stop' && !!reply.text.trim() && !reply.tools?.length
}

// 展示层会过滤任务工具和空的工具结果，必须用原始末条消息核实是否正常完成。
export function withHistoryStatus<M extends ChatTurnMsg>(messages: M[], raw: readonly AiSessionMessage[]): M[] {
  const lastByTurn = new Map<string, AiSessionMessage>()
  for (const entry of raw) {
    if (entry.turn_id) lastByTurn.set(entry.turn_id, entry)
  }
  return messages.map(m => {
    if (!m.turnId) return m
    const last = lastByTurn.get(m.turnId)
    if (!isConfirmedHistoryAnswer(last)) return { ...m, historyUnconfirmed: true }
    // 首答达到长度上限后，模型仍可消费追问并正常完成同一回合。
    return m.interruption ? { ...m, interruption: undefined } : m
  })
}

/** 同轮追问分隔了工具过程和最终答复。只在展示时派生，三种消息来源共用。 */
export interface TurnPresentation {
  turnPart?: 'process' | 'pending' | 'conclusion'
  processStreaming?: boolean
  processInterruption?: ChatTurnMsg['interruption']
  processRecoveredAt?: number
}

export function indexTurnPresentation(messages: readonly ChatTurnMsg[]) {
  const parts = new Map<number, TurnPresentation>()
  for (let next = 0; next < messages.length;) {
    const start = next++
    const id = messages[start].turnId
    if (!id) continue
    while (messages[next]?.turnId === id) next++
    const end = next - 1
    if (end === start || (end === start + 1 && messages[start].role === 'user')) continue
    const last = messages[end]
    const interruption = last.error ? 'error' : last.interruption
    const finalBlock = last.blocks?.findLast(b => b.kind === 'tool_group' || (b.kind === 'text' && b.text.trim()))
    const answered = last.role === 'assistant' && !last.streaming && !interruption && !last.historyUnconfirmed && !last.replayTruncated &&
      (finalBlock ? finalBlock.kind === 'text' : Boolean(last.text.trim()))
    const process: TurnPresentation = {
      turnPart: answered ? 'process' : 'pending',
      processStreaming: last.streaming,
      processInterruption: interruption,
      processRecoveredAt: last.recoveredAt,
    }
    for (let i = start; i < end; i++) {
      const m = messages[i]
      if (m.role !== 'assistant' || (!m.tools.some(t => !t.parentId) && !m.confirms.length)) continue
      parts.set(i, process)
      if (answered) parts.set(end, { turnPart: 'conclusion' })
    }
  }
  return parts
}
