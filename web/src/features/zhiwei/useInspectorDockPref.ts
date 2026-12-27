// 右侧检视台的持久偏好（auto | expanded | collapsed）、宽屏自动停靠与「本轮未看」标记。
// 持久偏好独立于会话级 HudUserPref：手动收起写 collapsed，手动展开/固定写 expanded，自动停靠不写入存储。
import { useCallback, useState } from 'react'
import { shouldAutoDockInspector } from './zhiweiHudModel'
import type { InspectorPersistedPref } from './zhiweiHudModel'

export const INSPECTOR_PREF_STORAGE_KEY = 'kubea_ai_inspector_pref'

export function readInspectorPersistedPref(): InspectorPersistedPref {
  try {
    const raw = localStorage.getItem(INSPECTOR_PREF_STORAGE_KEY)
    if (raw === 'collapsed' || raw === 'expanded') return raw
    return 'auto'
  } catch {
    return 'auto'
  }
}

export interface InspectorDockInput {
  sessionId: string
  turnSeq: number
  /** 本页发起的直播回合（turnBaselineFiles !== null）；历史会话与重连回放不自动停靠。 */
  liveTurn: boolean
  /** 只在流式期间自动停靠；回合结束后放宽舞台或切回会话都不再弹出。 */
  streaming: boolean
  enabled: boolean
  substantiveSignal: boolean
  hasTurnContent: boolean
  stageWidth: number
  isCompactViewport: boolean
  splitSessionActive: boolean
  rightPaneOpen: boolean
  inspectorVisible: boolean
  /** 自动停靠时在渲染期调用，只能是调用方组件自身的 setState。 */
  onAutoDock: () => void
}

function withKey(keys: ReadonlySet<string>, key: string): ReadonlySet<string> {
  return keys.has(key) ? keys : new Set(keys).add(key)
}

export function useInspectorDockPref(input: InspectorDockInput) {
  const [persistedPref, setPersistedPref] = useState<InspectorPersistedPref>(readInspectorPersistedPref)
  // 按 `${sessionId}:${turnSeq}` 逐轮记录，切到别的会话再切回来时仍算数。
  const [autoShownKeys, setAutoShownKeys] = useState<ReadonlySet<string>>(() => new Set())
  const [seenKeys, setSeenKeys] = useState<ReadonlySet<string>>(() => new Set())
  // 本轮用户关掉预览或收起右栏：之后既不自动停靠，也不自动弹出交付物。
  const [dismissedKeys, setDismissedKeys] = useState<ReadonlySet<string>>(() => new Set())
  const turnKey = `${input.sessionId}:${input.turnSeq}`

  const rememberPref = useCallback((next: InspectorPersistedPref) => {
    setPersistedPref(next)
    try {
      if (next === 'auto') localStorage.removeItem(INSPECTOR_PREF_STORAGE_KEY)
      else localStorage.setItem(INSPECTOR_PREF_STORAGE_KEY, next)
    } catch {
      // 隐私模式等写入失败时只在本页生效。
    }
  }, [])

  const markAutoShown = useCallback(() => setAutoShownKeys((prev) => withKey(prev, turnKey)), [turnKey])
  const markSeen = useCallback(() => setSeenKeys((prev) => withKey(prev, turnKey)), [turnKey])
  const markDismissed = useCallback(() => setDismissedKeys((prev) => withKey(prev, turnKey)), [turnKey])
  const dismissedThisTurn = dismissedKeys.has(turnKey)

  const autoDock =
    input.enabled &&
    shouldAutoDockInspector({
      liveTurn: input.liveTurn,
      streaming: input.streaming,
      substantiveSignal: input.substantiveSignal,
      persistedPref,
      stageWidth: input.stageWidth,
      isCompactViewport: input.isCompactViewport,
      splitSessionActive: input.splitSessionActive,
      rightPaneOpen: input.rightPaneOpen,
      currentTurnSeq: input.turnSeq,
      dismissedTurnSeq: dismissedThisTurn ? input.turnSeq : null,
      autoShownTurnSeq: autoShownKeys.has(turnKey) ? input.turnSeq : null,
    })

  // 渲染期同步调整（与 Workspace 同一组件），标记后 autoDock 立即转为 false，不会循环。
  if (autoDock) {
    setAutoShownKeys(withKey(autoShownKeys, turnKey))
    input.onAutoDock()
  }
  if (input.inspectorVisible && !seenKeys.has(turnKey)) setSeenKeys(withKey(seenKeys, turnKey))

  return {
    persistedPref,
    rememberPref,
    markAutoShown,
    markSeen,
    markDismissed,
    dismissedThisTurn,
    /** 本轮有 Todo / 子代理，但检视台与状态卡浮层本轮都未打开过。 */
    hasUnseenTurnContent: input.liveTurn && input.hasTurnContent && !seenKeys.has(turnKey),
  }
}
