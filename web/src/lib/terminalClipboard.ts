import type { Terminal } from '@xterm/xterm'
import { copyTextToClipboard } from './clipboard.ts'

export type ClipboardPermissionState = 'granted' | 'prompt' | 'denied' | 'unknown'

export type TerminalKeyAction = 'pass-to-xterm' | 'native-paste' | 'copy-selection' | 'ignore-non-keydown'

export interface TerminalKeyEventLike {
  type: string
  key: string
  code?: string
  keyCode: number
  ctrlKey: boolean
  shiftKey: boolean
  altKey: boolean
  metaKey: boolean
  isComposing?: boolean
}

export interface RightClickEnv {
  isSecureContext: boolean
  hasAsyncClipboardRead: boolean
  permissionState: ClipboardPermissionState
  shiftKey: boolean
  mouseTrackingActive?: boolean
}

export type RightClickMode = 'direct-async-paste' | 'native-context-menu' | 'pass-to-terminal-app'

export type ClipboardReadResult =
  | { status: 'ok'; text: string }
  | { status: 'empty' }
  | { status: 'unavailable' }
  | { status: 'denied' }

/**
 * 判断当前运行平台是否为 macOS / iPadOS / iOS
 */
export function isMacPlatform(platformHint?: string): boolean {
  const raw =
    platformHint ??
    (typeof navigator !== 'undefined' ? navigator.platform || navigator.userAgent : '')
  return /mac|iphone|ipad|ipod/i.test(raw)
}

/**
 * 纯决策函数：对终端键盘事件分类，决定放行给浏览器原生剪贴板还是交给 xterm.js 处理。
 * - `native-paste`: 返回 false 给 xterm 且不 preventDefault，让浏览器原生 paste 事件读取系统实时剪贴板。
 * - `copy-selection`: 仅在非 Mac 且存在选区时拦截 Ctrl+C / Ctrl+Shift+C / Ctrl+Insert 复制并取消选区。
 * - `pass-to-xterm`: 其余按键（含无选区 Ctrl+C 发送 SIGINT、输入法组词态、Ctrl+D/Z/K 等）交还 xterm.js。
 */
export function classifyTerminalKeyEvent(
  e: TerminalKeyEventLike,
  ctx: { isMac: boolean; hasSelection: boolean },
): TerminalKeyAction {
  if (e.isComposing) {
    return 'pass-to-xterm'
  }

  const keyLower = (e.key || '').toLowerCase()
  const isV = e.code === 'KeyV' || keyLower === 'v' || e.keyCode === 86
  const isC = e.code === 'KeyC' || keyLower === 'c' || e.keyCode === 67
  const isInsert = e.code === 'Insert' || e.key === 'Insert' || e.keyCode === 45

  // 粘贴快捷键：Ctrl+V / Ctrl+Shift+V (Win/Linux)、Cmd+V / Cmd+Shift+V (Mac)、Shift+Insert (全平台)
  const isWinLinuxPaste = !ctx.isMac && e.ctrlKey && !e.altKey && !e.metaKey && isV
  const isMacPaste = ctx.isMac && e.metaKey && !e.ctrlKey && !e.altKey && isV
  const isShiftInsert = e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey && isInsert

  if (isWinLinuxPaste || isMacPaste || isShiftInsert) {
    return 'native-paste'
  }

  // 复制快捷键（非 Mac）：存在选区时拦截 Ctrl+C / Ctrl+Shift+C / Ctrl+Insert 复制；无选区时 Ctrl+C 必须透传 SIGINT
  const isWinLinuxCopy =
    !ctx.isMac &&
    ctx.hasSelection &&
    e.ctrlKey &&
    !e.altKey &&
    !e.metaKey &&
    (isC || (!e.shiftKey && isInsert))

  if (isWinLinuxCopy) {
    return e.type === 'keydown' ? 'copy-selection' : 'ignore-non-keydown'
  }

  return 'pass-to-xterm'
}

/**
 * 纯决策函数：决定终端右键的响应策略。
 * - 鼠标追踪激活（vim/tmux）且未按 Shift：交还终端应用处理，不弹窗也不粘贴。
 * - 按住 Shift、非安全上下文（HTTP 内网）或剪贴板读取受限/被拒：放行浏览器原生右键菜单（命中预定位 textarea 展示可用「粘贴」）。
 * - HTTPS 安全上下文且具备读取能力且权限未拒：直接读取系统剪贴板一键粘贴。
 */
export function resolveRightClickMode(env: RightClickEnv): RightClickMode {
  if (env.mouseTrackingActive && !env.shiftKey) {
    return 'pass-to-terminal-app'
  }
  if (env.shiftKey) {
    return 'native-context-menu'
  }
  if (env.isSecureContext && env.hasAsyncClipboardRead && env.permissionState !== 'denied') {
    return 'direct-async-paste'
  }
  return 'native-context-menu'
}

/**
 * 检测当前上下文是否支持直接异步读取系统剪贴板（仅 HTTPS / localhost 安全上下文可用）
 */
export function canUseDirectClipboardRead(): boolean {
  return (
    typeof window !== 'undefined' &&
    Boolean(window.isSecureContext) &&
    typeof navigator !== 'undefined' &&
    typeof navigator.clipboard?.readText === 'function'
  )
}

/**
 * 实时读取操作系统剪贴板文本（绝不使用过期页面内存缓存）
 */
export async function readSystemClipboard(): Promise<ClipboardReadResult> {
  if (!canUseDirectClipboardRead()) {
    return { status: 'unavailable' }
  }
  try {
    const text = await navigator.clipboard.readText()
    return text ? { status: 'ok', text } : { status: 'empty' }
  } catch {
    return { status: 'denied' }
  }
}

/**
 * 将文本写入系统剪贴板：安全上下文优先 Async Clipboard API，HTTP 内网或被拒时回退同步 execCommand('copy')
 */
export async function writeTerminalClipboard(text: string, restoreFocus?: () => void): Promise<boolean> {
  const ok = await copyTextToClipboard(text)
  if (text) restoreFocus?.()
  return ok
}

/**
 * 向 xterm 终端安全粘贴文本（归一化 CRLF 并通过 term.paste 自动激活 Bracketed Paste 保护 vi 缩进）
 */
export function pasteTextIntoTerminal(term: Terminal, rawText: string): void {
  if (!rawText) return
  const normalized = rawText.replace(/\r\n/g, '\n')
  term.paste(normalized)
}

function positionTextareaUnderPointer(container: HTMLElement, term: Terminal, e: MouseEvent): boolean {
  const ta = term.textarea
  if (!ta) return false
  const screenEl =
    (typeof container.querySelector === 'function'
      ? (container.querySelector('.xterm-screen') as HTMLElement | null)
      : null) ??
    term.element ??
    container
  const rect = screenEl.getBoundingClientRect()
  const left = Math.max(0, e.clientX - rect.left - 10)
  const top = Math.max(0, e.clientY - rect.top - 10)
  ta.style.width = '20px'
  ta.style.height = '20px'
  ta.style.left = `${left}px`
  ta.style.top = `${top}px`
  ta.style.zIndex = '1000'

  const sel = term.hasSelection() ? term.getSelection() : ''
  ta.value = sel
  try {
    ta.focus({ preventScroll: true })
  } catch {
    ta.focus()
  }
  if (sel) {
    ta.select()
  } else if (typeof ta.setSelectionRange === 'function') {
    ta.setSelectionRange(0, 0)
  }
  return true
}

function resetPositionedTextarea(term: Terminal): void {
  const ta = term.textarea
  if (!ta) return
  ta.style.width = '0px'
  ta.style.height = '0px'
  ta.style.zIndex = '-5'
  if (ta.value) {
    ta.value = ''
  }
}

export interface BindTerminalClipboardOptions {
  onCopied?: (charCount: number) => void
  onPasted?: (charCount: number) => void
  onClipboardEmpty?: () => void
  onPasteDenied?: () => void
  /** @deprecated 保留字段以兼容既有签名；HTTP 右键现已放行原生菜单实时读取系统剪贴板 */
  onEmptyPasteInHttp?: () => void
}

const MODIFIER_KEYS = new Set(['Shift', 'Control', 'Alt', 'Meta', 'CapsLock', 'NumLock', 'ScrollLock'])

/**
 * 为 xterm.js 容器挂载完整的跨应用剪贴板与快捷键体验：
 * 1. Ctrl+V / Ctrl+Shift+V / Cmd+V / Shift+Insert 放行浏览器原生 paste，直接读取操作系统最新剪贴板
 * 2. 有选区时支持 Ctrl+C / Ctrl+Shift+C / Ctrl+Insert 复制并清选区，无选区时 Ctrl+C 保持发送 SIGINT
 * 3. 左键划选松开自动复制选中文本
 * 4. 右键在 HTTPS 权限可用时直贴系统剪贴板；HTTP 或权限受限时预定位 textarea 放行原生右键菜单（点击「粘贴」即时生效）
 */
export function bindTerminalClipboard(
  container: HTMLElement,
  term: Terminal,
  options: BindTerminalClipboardOptions = {},
): () => void {
  const isMac = isMacPlatform()
  let pointerSelecting = false
  let textareaElevated = false
  let copyTimer: number | null = null
  let disposed = false
  let clipboardReadPermission: ClipboardPermissionState = 'unknown'
  let permStatus: PermissionStatus | null = null

  const clearElevatedTextarea = () => {
    if (!textareaElevated) return
    textareaElevated = false
    resetPositionedTextarea(term)
  }

  const restoreFocusIfAlive = () => {
    if (!disposed) {
      term.focus()
    }
  }

  const onPermissionChange = () => {
    if (permStatus) {
      clipboardReadPermission = permStatus.state
    }
  }

  if (
    typeof window !== 'undefined' &&
    window.isSecureContext &&
    typeof navigator !== 'undefined' &&
    typeof navigator.permissions?.query === 'function'
  ) {
    try {
      void navigator.permissions
        .query({ name: 'clipboard-read' as PermissionName })
        .then((status) => {
          if (disposed) return
          permStatus = status
          clipboardReadPermission = status.state
          status.addEventListener('change', onPermissionChange)
        })
        .catch(() => {
          // 忽略不支持 clipboard-read 权限查询的浏览器
        })
    } catch {
      // Firefox / Safari 查询 clipboard-read 可能同步抛出 TypeError
    }
  }

  const getRightClickMode = (shiftKey: boolean): RightClickMode => {
    const mouseTrackingActive = Boolean(term.element?.classList?.contains('enable-mouse-events'))
    return resolveRightClickMode({
      isSecureContext: typeof window !== 'undefined' && Boolean(window.isSecureContext),
      hasAsyncClipboardRead: typeof navigator !== 'undefined' && typeof navigator.clipboard?.readText === 'function',
      permissionState: clipboardReadPermission,
      shiftKey,
      mouseTrackingActive,
    })
  }

  term.attachCustomKeyEventHandler((e) => {
    const action = classifyTerminalKeyEvent(e, { isMac, hasSelection: term.hasSelection() })
    if (action === 'native-paste') {
      // 返回 false 让 xterm 不截获、不 preventDefault，由浏览器对已聚焦 textarea 派发原生 paste
      return false
    }
    if (action === 'copy-selection') {
      const selected = term.getSelection()
      if (!selected) return true
      e.preventDefault()
      const keyLower = (e.key || '').toLowerCase()
      const isC = e.code === 'KeyC' || keyLower === 'c' || e.keyCode === 67
      if (!e.shiftKey && isC) {
        term.clearSelection()
      }
      void writeTerminalClipboard(selected, restoreFocusIfAlive).then((ok) => {
        if (ok && !disposed) {
          options.onCopied?.(selected.length)
        }
      })
      return false
    }
    if (action === 'ignore-non-keydown') {
      return false
    }
    return true
  })

  // 捕获阶段监听原生 paste：仅清理选区、触发粘贴提示与复位 textarea，绝不调用 term.paste()（由 xterm 自带 handlePasteEvent 单次投递）
  const onPasteCapture = (e: ClipboardEvent) => {
    const text = e.clipboardData?.getData('text/plain') ?? ''
    if (text) {
      if (term.hasSelection()) {
        term.clearSelection()
      }
      options.onPasted?.(text.length)
    }
    queueMicrotask(clearElevatedTextarea)
  }

  const onCopyCapture = () => {
    if (textareaElevated) {
      queueMicrotask(clearElevatedTextarea)
    }
  }

  const onKeyDownCapture = (e: KeyboardEvent) => {
    if (!textareaElevated) return
    if (e.key === 'Escape' || !MODIFIER_KEYS.has(e.key)) {
      clearElevatedTextarea()
    }
  }

  const onMouseDownCapture = (e: MouseEvent) => {
    if (e.button === 0) {
      pointerSelecting = true
      clearElevatedTextarea()
      return
    }
    if (e.button === 2 && getRightClickMode(e.shiftKey) === 'native-context-menu') {
      textareaElevated = positionTextareaUnderPointer(container, term, e)
    }
  }

  const onWindowMouseDownCapture = (e: MouseEvent) => {
    if (e.button === 0) {
      clearElevatedTextarea()
    }
  }

  const onMouseUp = (e: MouseEvent) => {
    if (e.button !== 0 || !pointerSelecting) return
    pointerSelecting = false

    if (copyTimer !== null) {
      window.clearTimeout(copyTimer)
    }
    copyTimer = window.setTimeout(() => {
      copyTimer = null
      if (disposed || !term.hasSelection()) return
      const selected = term.getSelection()
      if (!selected) return
      void writeTerminalClipboard(selected, restoreFocusIfAlive).then((ok) => {
        if (ok && !disposed) {
          options.onCopied?.(selected.length)
        }
      })
    }, 16)
  }

  const onContextMenuCapture = (e: MouseEvent) => {
    const mode = getRightClickMode(e.shiftKey)
    if (mode === 'native-context-menu') {
      // 放行浏览器原生右键菜单，用户点击「粘贴」即可从操作系统实时剪贴板写入（HTTP 下同样有效）
      // 同步标记 elevated，覆盖 macOS Ctrl+Click 或键盘呼出菜单的场景，确保后续失焦/按键可复位
      textareaElevated = true
      return
    }
    if (mode === 'pass-to-terminal-app') {
      e.preventDefault()
      e.stopPropagation()
      return
    }

    e.preventDefault()
    e.stopPropagation()
    clearElevatedTextarea()
    term.focus()

    void readSystemClipboard().then((res) => {
      if (disposed) return
      if (res.status === 'ok') {
        if (term.hasSelection()) {
          term.clearSelection()
        }
        pasteTextIntoTerminal(term, res.text)
        options.onPasted?.(res.text.length)
      } else if (res.status === 'empty') {
        options.onClipboardEmpty?.()
      } else {
        clipboardReadPermission = 'denied'
        options.onPasteDenied?.()
      }
    })
  }

  const boundTextarea = term.textarea
  if (boundTextarea && typeof boundTextarea.addEventListener === 'function') {
    boundTextarea.addEventListener('blur', clearElevatedTextarea)
  }
  container.addEventListener('mousedown', onMouseDownCapture, true)
  container.addEventListener('keydown', onKeyDownCapture, true)
  container.addEventListener('copy', onCopyCapture, true)
  container.addEventListener('paste', onPasteCapture, true)
  container.addEventListener('contextmenu', onContextMenuCapture, true)
  window.addEventListener('mousedown', onWindowMouseDownCapture, true)
  window.addEventListener('mouseup', onMouseUp)

  return () => {
    disposed = true
    if (copyTimer !== null) {
      window.clearTimeout(copyTimer)
    }
    if (permStatus) {
      permStatus.removeEventListener('change', onPermissionChange)
    }
    clearElevatedTextarea()
    if (boundTextarea && typeof boundTextarea.removeEventListener === 'function') {
      boundTextarea.removeEventListener('blur', clearElevatedTextarea)
    }
    term.attachCustomKeyEventHandler(() => true)
    container.removeEventListener('mousedown', onMouseDownCapture, true)
    container.removeEventListener('keydown', onKeyDownCapture, true)
    container.removeEventListener('copy', onCopyCapture, true)
    container.removeEventListener('paste', onPasteCapture, true)
    container.removeEventListener('contextmenu', onContextMenuCapture, true)
    window.removeEventListener('mousedown', onWindowMouseDownCapture, true)
    window.removeEventListener('mouseup', onMouseUp)
  }
}
