// 6.5 跨窗口 BroadcastChannel 同态同步总线 (kubea_cowork_sync) —— Open Claude UI (CDS 2.0)
// 当任一浏览器标签页切换主题/色调/密度、修改音效开关、置顶重排会话或批准/拒绝 AI 待确认工具时，
// 其余所有打开的标签页实现 0ms 状态同态刷新。
import { useEffect } from 'react'
import type { AccentTheme, DensityMode, ThemePreference } from '../theme'

export interface CrdFavoriteBroadcastItem {
  name: string
  kind: string
  plural: string
  group: string
  scope: 'Namespaced' | 'Cluster'
  brandKey?: string
  ecosystem?: string
}

export type CoworkSyncEvent =
  | { type: 'theme_changed'; themePreference: ThemePreference }
  | { type: 'accent_changed'; accentTheme: AccentTheme }
  | { type: 'density_changed'; density: DensityMode }
  | { type: 'sfx_changed'; enabled: boolean }
  | { type: 'ns_favs_reordered'; favs: string[] }
  | { type: 'crd_favs_changed'; favs: CrdFavoriteBroadcastItem[] }
  | { type: 'ai_session_updated'; sessionId?: string }
  | { type: 'ai_confirm_resolved'; sessionId?: string; confirmId?: string }

const CHANNEL_NAME = 'kubea_cowork_sync'

let sharedChannel: BroadcastChannel | null = null

function getChannel(): BroadcastChannel | null {
  if (typeof window === 'undefined' || typeof window.BroadcastChannel !== 'function') {
    return null
  }
  if (!sharedChannel) {
    try {
      sharedChannel = new window.BroadcastChannel(CHANNEL_NAME)
    } catch {
      return null
    }
  }
  return sharedChannel
}

export function publishSyncEvent(evt: CoworkSyncEvent): void {
  const ch = getChannel()
  if (!ch) return
  try {
    ch.postMessage(evt)
  } catch {
    // ignore postMessage errors on closed channel
  }
}

function isCoworkSyncEvent(data: unknown): data is CoworkSyncEvent {
  return Boolean(data && typeof data === 'object' && 'type' in data && typeof data.type === 'string')
}

export function useSyncChannel(handler: (evt: CoworkSyncEvent) => void): void {
  useEffect(() => {
    const ch = getChannel()
    if (!ch) return
    const onMessage = (e: MessageEvent<unknown>) => {
      if (isCoworkSyncEvent(e.data)) {
        handler(e.data)
      }
    }
    ch.addEventListener('message', onMessage)
    return () => ch.removeEventListener('message', onMessage)
  }, [handler])
}
