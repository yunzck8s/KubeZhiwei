// 知微台运行中回合控制纯逻辑（stop / steer / follow_up 代次与草稿守卫）。
// 保持零 React / DOM 依赖，供 useZhiweiChatController 与 Node 单测共用。
import type { AiSession, SteerMode } from '../../api/ai.ts'
import {
  isHarnessUnsupportedError,
  isSteerUnavailableError,
  type SteerChatRequest,
} from '../../api/aiHarness.ts'
import type { ZhiweiStore } from '../../stores/useZhiweiStore.ts'
import {
  canSendTurnControl,
  isMatchingTurnGeneration,
  isTurnIdRequiredError,
  isTurnMismatchError,
  resolveEffectiveControlTurnId,
} from './zhiweiTurnGuard.ts'

export interface TurnActionNotifier {
  warning: (msg: string) => void
  error: (msg: string) => void
}

export interface StopSessionActionDeps {
  getState: () => ZhiweiStore
  newSessionId: string
  stopChatFn: (sessionId: string, turnId?: string) => Promise<unknown>
  finishTurn: (sessionId: string) => void
  message: TurnActionNotifier
}

export async function executeStopSessionAction(
  deps: StopSessionActionDeps,
  sid: string,
  explicitTurnId?: string,
): Promise<boolean> {
  if (!sid || sid === deps.newSessionId) return false
  const store = deps.getState()
  const rtBefore = store.sessionsById[sid]
  const targetTurnId = resolveEffectiveControlTurnId(rtBefore, store.activeRuns[sid], explicitTurnId)
  if (!canSendTurnControl(targetTurnId)) {
    deps.message.warning('正在同步当前回合标识，暂无法停止，请稍候重试')
    return false
  }
  const expectedTurnSeq = rtBefore?.turnSeq
  const hadLocalStream = Boolean(rtBefore?.abortFn || rtBefore?.streaming)
  try {
    await deps.stopChatFn(sid, targetTurnId)
  } catch (e) {
    if (isTurnMismatchError(e) || isTurnIdRequiredError(e)) {
      deps.message.warning('目标回合已切换或结束，未停止当前新回合')
      return false
    }
    deps.message.error('停止失败：' + (e as Error).message)
    return false
  }
  const afterState = deps.getState()
  const afterRt = afterState.sessionsById[sid]
  if (
    !isMatchingTurnGeneration({
      activeTurnId: afterRt?.activeTurnId,
      expectedTurnId: targetTurnId,
      activeTurnSeq: afterRt?.turnSeq,
      expectedTurnSeq,
      hadLocalStream,
      afterHasLocalStream: Boolean(afterRt?.abortFn || afterRt?.streaming),
      afterAwaitingLocalTurnStart: Boolean(afterRt?.awaitingLocalTurnStart),
      requireTurnSeq: true,
    })
  ) {
    return false
  }
  afterState.stopAndClearSessionStream(sid)
  deps.finishTurn(sid)
  return true
}

export interface SteerMessageActionDeps {
  getState: () => ZhiweiStore
  newSessionId: string
  steerChatFn: (body: SteerChatRequest) => Promise<void>
  resolveSessionMeta: (sid: string) => AiSession | null
  isSessionReadonlyLegacy: (sid: string) => boolean
  message: TurnActionNotifier
}

export async function executeSteerMessageAction(
  deps: SteerMessageActionDeps,
  targetSid: string,
  text: string,
  mode: SteerMode,
  explicitTurnId?: string,
  source: 'draft' | 'staged' = 'draft',
): Promise<boolean> {
  const msg = text.trim()
  if (!targetSid || targetSid === deps.newSessionId || !msg) return false
  if (!deps.resolveSessionMeta(targetSid)) {
    deps.message.warning('正在加载会话元信息，请稍后再试，草稿已保留')
    return false
  }
  if (deps.isSessionReadonlyLegacy(targetSid)) {
    deps.message.warning('该历史会话为旧版引擎记录，仅支持只读查看，请新建对话继续')
    return false
  }
  const store = deps.getState()
  const rtBefore = store.sessionsById[targetSid]
  const targetTurnId = resolveEffectiveControlTurnId(rtBefore, store.activeRuns[targetSid], explicitTurnId)
  if (!canSendTurnControl(targetTurnId)) {
    deps.message.warning('正在同步当前回合标识，暂不可插话或排队追问，草稿已保留')
    return false
  }
  const expectedTurnSeq = rtBefore?.turnSeq
  const submittedDraft = store.draftsById[targetSid] ?? ''
  try {
    await deps.steerChatFn({ session_id: targetSid, turn_id: targetTurnId, message: msg, mode })
    if (source === 'staged') return true
    const afterState = deps.getState()
    const afterRt = afterState.sessionsById[targetSid]
    const currentDraft = afterState.draftsById[targetSid] ?? ''
    if (
      isMatchingTurnGeneration({
        activeTurnId: afterRt?.activeTurnId,
        expectedTurnId: targetTurnId,
        activeTurnSeq: afterRt?.turnSeq,
        expectedTurnSeq,
        afterAwaitingLocalTurnStart: Boolean(afterRt?.awaitingLocalTurnStart),
      }) &&
      afterState.userId === store.userId &&
      currentDraft === submittedDraft
    ) {
      afterState.setSessionDraftInput(targetSid, '')
    }
    return true
  } catch (e) {
    if (isTurnMismatchError(e) || isTurnIdRequiredError(e)) {
      deps.message.warning('目标回合已切换或结束，未向新回合插话，草稿已保留')
    } else if (isSteerUnavailableError(e)) {
      deps.message.warning('当前回合暂不可插话或排队追问（如正在初始化、收尾或等待切换），草稿已保留')
    } else if (isHarnessUnsupportedError(e)) {
      deps.message.warning('当前会话引擎不支持运行中插话或排队追问，草稿已保留，请等待回合结束或新建 Pi 会话')
    } else {
      deps.message.error((mode === 'steer' ? '插话纠偏失败：' : '排队追问失败：') + (e as Error).message)
    }
    return false
  }
}

export function createPendingSendSnapshot<TFile>(args: {
  draftText: string
  userMsgText: string
  pendingFiles: readonly TFile[]
  uploadedPaths: readonly string[]
  realSid: string
  setPendingFiles: (updater: (cur: TFile[]) => TFile[]) => void
  setAttachedPathsBySession: (updater: (prev: Record<string, string[]>) => Record<string, string[]>) => void
}): { draftText: string; userMsgText: string; onRestore: () => void } {
  const { draftText, userMsgText, pendingFiles, uploadedPaths, realSid, setPendingFiles, setAttachedPathsBySession } = args
  return {
    draftText,
    userMsgText,
    onRestore: () => {
      if (pendingFiles.length > 0) {
        setPendingFiles((cur) => [...pendingFiles.filter((file) => !cur.includes(file)), ...cur])
      }
      if (uploadedPaths.length > 0) {
        const dropSet = new Set(uploadedPaths)
        setAttachedPathsBySession((prev) => ({
          ...prev,
          [realSid]: (prev[realSid] ?? []).filter((p) => !dropSet.has(p)),
        }))
      }
    },
  }
}
