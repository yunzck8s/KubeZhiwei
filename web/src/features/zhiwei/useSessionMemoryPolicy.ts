import { useEffect } from 'react'
import { getAiSessionDetail, isInvestigateSession, isLegacyInspectionSession, isScheduleSession } from '../../api/ai'
import { setSessionMemoryPolicy, type MemoryPolicy } from '../../api/aiMemory'
import { notify } from '../../lib/notify'
import { useZhiweiMemoryEvents } from '../../stores/useZhiweiMemoryEvents'
import { NEW_SESSION_ID, useZhiweiStore } from '../../stores/useZhiweiStore'
import { loadDisabledMemorySessions } from '../../stores/zhiweiStorageModel'

const state = useZhiweiMemoryEvents.getState
const saving = new Set<string>()
const policyKey = (sid: string) => JSON.stringify([state().userId, sid])

function validPolicy(value: Partial<MemoryPolicy>): value is MemoryPolicy {
  return Number.isSafeInteger(value.policy_revision) && (value.policy_revision ?? 0) >= 1 && typeof value.memory_disabled === 'boolean'
}

// resolved 可能是重连回放。只接收正版本，不把临时降级或旧帧反向提交给服务端。
export function resolveMemoryTurn(sid: string, data: Partial<MemoryPolicy> & { memory_warning?: string }) {
  // 共享会话的公共帧不含本人策略，不能据此清除当前回合的降级提示。
  if (data.memory_disabled == null && data.policy_revision == null && data.memory_warning == null) return
  const store = state()
  if (!sid || sid === NEW_SESSION_ID || !store.userId || store.userId !== useZhiweiStore.getState().userId) return
  if (validPolicy(data)) {
    if ((store.policyRevisionBySession[sid] ?? 0) > data.policy_revision) return
    if (!saving.has(policyKey(sid)) && (data.memory_disabled || !chatMemoryChoice(sid))) {
      store.applyPolicy(sid, data)
    }
  }
  const temporaryDisabled = data.memory_disabled === true && !validPolicy(data)
  const warning = data.memory_warning?.trim() || (temporaryDisabled ? '记忆设置暂不可用，本轮已停用记忆' : '')
  store.setMemoryTurnStatus(sid, warning, temporaryDisabled)
}

// 仅把旧浏览器中的停用选择上传。服务端已确认的策略不能被迟到的详情覆盖。
export function hydrateMemoryPolicy(sid: string, detail: Partial<MemoryPolicy>) {
  if (saving.has(policyKey(sid))) return
  if (!validPolicy(detail)) {
    if (detail.memory_disabled === true) state().setMemoryTurnStatus(sid, '记忆设置暂不可用，请刷新重试', true, true)
    return
  }
  if ((state().policyRevisionBySession[sid] ?? 0) > detail.policy_revision) return
  if (!detail.memory_disabled && chatMemoryChoice(sid)) {
    void savePolicy(sid, true, detail.policy_revision)
  } else {
    state().applyPolicy(sid, detail)
  }
}

async function savePolicy(sid: string, disabled: boolean, revision?: number) {
  const key = policyKey(sid)
  if (saving.has(key)) return
  saving.add(key)
  if (disabled) state().setMemoryDisabled(sid, true)
  try {
    const expected = revision ?? (await getAiSessionDetail(sid)).policy_revision
    if (key !== policyKey(sid)) return
    if (expected == null || expected < 1) throw new Error('请刷新获取策略版本')
    const saved = await setSessionMemoryPolicy(sid, disabled, expected)
    if (key !== policyKey(sid)) return
    if (!validPolicy(saved) || saved.memory_disabled !== disabled) throw new Error('请重新核对会话设置')
    state().applyPolicy(sid, saved)
  } catch {
    if (key !== policyKey(sid)) return
    state().setMemoryDisabled(sid, true)
    notify.error('会话记忆设置未同步，本机保持停用', {
      toasterId: 'ai',
      action: { label: '重试', onClick: () => {
        if (key === policyKey(sid)) void savePolicy(sid, disabled)
      } },
    })
  } finally {
    saving.delete(key)
  }
}

export async function refreshMemoryPolicy(sid: string) {
  const key = policyKey(sid)
  try {
    const detail = await getAiSessionDetail(sid)
    if (key === policyKey(sid)) hydrateMemoryPolicy(sid, detail)
  } catch {
    if (key === policyKey(sid)) notify.warning('会话记忆设置暂不可用，请刷新重试', { toasterId: 'ai' })
  }
}

// 已确认的会话由服务端继承。首轮或离线时只允许发送更严格的选择。
export function chatMemoryChoice(sid: string) {
  if (!state().memoryDisabledBySession[sid]) return undefined
  return sid === NEW_SESSION_ID || state().policyRevisionBySession[sid] == null ||
    loadDisabledMemorySessions(state().userId)[sid] || undefined
}

export function useSessionMemoryPolicy(sid: string) {
  const memoryDisabled = useZhiweiMemoryEvents((s) => !!s.memoryDisabledBySession[sid])
  useEffect(() => {
    if (!sid || sid === NEW_SESSION_ID) return
    const onFocus = () => void refreshMemoryPolicy(sid)
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [sid])
  function toggleMemory() {
    if (sid === NEW_SESSION_ID) state().setMemoryDisabled(sid, !memoryDisabled)
    else void savePolicy(sid, !memoryDisabled, state().policyRevisionBySession[sid])
  }
  return { memoryDisabled, toggleMemory }
}

export function usePersonalMemoryTarget(sid: string) {
  const session = useZhiweiStore((s) => s.sessionMetaById[sid])
  const disabled = useZhiweiMemoryEvents((s) => s.memoryDisabledBySession[sid] || s.turnStatusBySession[sid]?.temporaryDisabled)
  if (disabled || typeof session?.title !== 'string' || isInvestigateSession(session) || isLegacyInspectionSession(session) || isScheduleSession(session)) return null
  return session.context?.cluster ?? session.source_cluster ?? ''
}
