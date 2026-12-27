import type { ReactNode } from 'react'
import { toast } from 'sonner'

/**
 * antd `App.useApp().message` 的 sonner 兼容层（迁移期，P2 批量替换调用点时使用）。
 * 形参与 antd 一致：
 *   message.success(content, duration?, onClose?)  或  message.success({ content, key, duration, onClose })
 * - duration 单位为秒，0 表示不自动关闭；未传时用 <Toaster duration={3000}>（与 antd 默认 3 秒一致）。
 * - 相同 key 原地更新同一条（loading → success 的用法）；更新时未传 duration 会回到默认时长。
 * - onClose 只触发一次：自动关闭走 onAutoClose，手动 / 滑动 / dismiss() 走 onDismiss。
 * - 返回关闭函数。
 * 有意与 antd 不同：message.loading 未传 duration 时默认 0（一直显示，直到同 key 更新或 dismiss），
 *   因为本项目用法是「进行中」提示；antd 文档里它同样可 duration=0，这里把它作为默认。
 * shortcut: 只覆盖 success / error / warning / info / loading / open / destroy，不支持 antd 的 className / style / icon，
 *   也没有 .then()（仓库中无 message.xxx().then( 用法）。
 */
export type MessageType = 'success' | 'error' | 'warning' | 'info' | 'loading'
export interface MessageConfig {
  content: ReactNode
  key?: string | number
  duration?: number
  onClose?: () => void
  type?: MessageType
}
export type MessageArg = ReactNode | MessageConfig

/** sonner toast 的最小形状；测试里传入 mock。 */
export interface ToastLike {
  success: ToastFn
  error: ToastFn
  warning: ToastFn
  info: ToastFn
  loading: ToastFn
  dismiss: (id?: string | number) => unknown
}
type ToastFn = (content: ReactNode, opts?: { id?: string | number; duration?: number; onAutoClose?: () => void; onDismiss?: () => void }) => string | number

function isConfig(arg: MessageArg): arg is MessageConfig {
  return typeof arg === 'object' && arg !== null && !Array.isArray(arg) && 'content' in arg
}

export function createMessage(t: ToastLike) {
  const show = (type: MessageType, arg: MessageArg, durationSec?: number, onClose?: () => void): (() => void) => {
    const cfg: MessageConfig = isConfig(arg) ? arg : { content: arg }
    const seconds = cfg.duration ?? durationSec
    const close = cfg.onClose ?? onClose
    const id = t[type](cfg.content, {
      id: cfg.key,
      duration: seconds === undefined ? undefined : seconds === 0 ? Infinity : seconds * 1000,
      onAutoClose: close,
      onDismiss: close,
    })
    return () => {
      t.dismiss(id)
    }
  }
  return {
    success: (arg: MessageArg, duration?: number, onClose?: () => void) => show('success', arg, duration, onClose),
    error: (arg: MessageArg, duration?: number, onClose?: () => void) => show('error', arg, duration, onClose),
    warning: (arg: MessageArg, duration?: number, onClose?: () => void) => show('warning', arg, duration, onClose),
    info: (arg: MessageArg, duration?: number, onClose?: () => void) => show('info', arg, duration, onClose),
    loading: (arg: MessageArg, duration?: number, onClose?: () => void) => show('loading', arg, duration ?? 0, onClose),
    open: (cfg: MessageConfig) => show(cfg.type ?? 'info', cfg),
    destroy: (key?: string | number) => {
      t.dismiss(key)
    },
  }
}

export const message = createMessage(toast as unknown as ToastLike)

export function useMessage(): typeof message {
  return message
}
