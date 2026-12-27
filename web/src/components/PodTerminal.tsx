import { forwardRef, useCallback, useEffect, useImperativeHandle, useRef, useState } from 'react'
import { ClipboardPaste, CornerDownLeft, Eraser, Maximize2, Minimize2, Type } from 'lucide-react'
import { withAuthTicket } from '../api/auth'
import { useApp } from '../context/AppContext'
import { Terminal } from '@xterm/xterm'
import type { ITheme } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import {
  bindTerminalClipboard,
  canUseDirectClipboardRead,
  isMacPlatform,
  pasteTextIntoTerminal,
  readSystemClipboard,
} from '../lib/terminalClipboard'
import { Mono, StatusDot } from './ui'
import type { StatusDotKind } from './ui'
import { CdsButton } from './cds/CdsButton'
import { MorphSurface } from './motion/MorphSurface'
import { Popover, PopoverContent, PopoverTrigger } from './ui/popover'
import { Textarea } from './ui/textarea'
import { SimpleTooltip } from './ui/tooltip'
import { Text } from './ui/typography'

// 命令行注入句柄：父组件可经此把命令打进真实 bash（用于 Arthas 上传完成后一键执行）
export interface PodTerminalHandle {
  sendInput: (data: string) => void
}

const FONT_SIZES = [12, 13, 14, 15, 16, 18] as const
const FONT_SIZE_STORAGE_KEY = 'kubea_pod_term_font_size'

function loadSavedFontSize(): number {
  try {
    const raw = window.localStorage.getItem(FONT_SIZE_STORAGE_KEY)
    const parsed = raw ? Number.parseInt(raw, 10) : NaN
    if ((FONT_SIZES as readonly number[]).includes(parsed)) {
      return parsed
    }
  } catch {
    // 忽略隐私模式等 storage 异常
  }
  return 13
}

const CDS_DARK_TERM_THEME: ITheme = {
  background: '#0b0b0b',
  foreground: '#f5f5f3',
  cursor: '#d97757',
  selectionBackground: 'rgba(217, 119, 87, 0.32)',
  black: '#383835',
  red: '#f87171',
  green: '#3fb950',
  yellow: '#e39e36',
  blue: '#60a5fa',
  magenta: '#a78bfa',
  cyan: '#38bdf8',
  white: '#c9c8be',
  brightBlack: '#6d6b67',
  brightRed: '#fca5a5',
  brightGreen: '#4ade80',
  brightYellow: '#facc15',
  brightBlue: '#93c5fd',
  brightMagenta: '#c4b5fd',
  brightCyan: '#7dd3fc',
  brightWhite: '#ffffff',
}

const CDS_LIGHT_TERM_THEME: ITheme = {
  background: '#f9f9f7',
  foreground: '#151515',
  cursor: '#c6613f',
  selectionBackground: 'rgba(198, 97, 63, 0.24)',
  black: '#151515',
  red: '#d1242f',
  green: '#1a7f37',
  yellow: '#c26d17',
  blue: '#2563eb',
  magenta: '#7c3aed',
  cyan: '#0284c7',
  white: '#6d6b67',
  brightBlack: '#454442',
  brightRed: '#b91c1c',
  brightGreen: '#15803d',
  brightYellow: '#b45309',
  brightBlue: '#1d4ed8',
  brightMagenta: '#6d28d9',
  brightCyan: '#0369a1',
  brightWhite: '#52514e',
}

// Pod 终端 WebSocket 与主 API 合用同一端口（同源 /ws），避免 NodePort/Ingress
// 场景下外部端口与容器端口不一致导致连不上。协议 { operation: 'stdin'|'resize'|'ping', data, rows, cols }。
// shell 参数（bash|sh）选择容器内要 exec 的 shell。

// 各容器探测出的可用 shell（bash 不存在回退 sh 后记录）：手动重连（组件按 key 重挂）时沿用，不重复探测
const shellCache = new Map<string, 'bash' | 'sh'>()

export type PodTerminalShellMode = 'auto' | 'bash' | 'sh'
export type PodTerminalConnState = 'connecting' | 'connected' | 'closed' | 'error'

type ConnState = PodTerminalConnState

export const PodTerminal = forwardRef<
  PodTerminalHandle,
  {
    podName: string
    container: string
    namespace: string
    cluster: string
    shell?: PodTerminalShellMode
    fillHeight?: boolean
    onConnStateChange?: (state: PodTerminalConnState) => void
  }
>(function PodTerminal(
  { podName, container, namespace, cluster, shell: preferredShell = 'auto', fillHeight = false, onConnStateChange },
  handleRef,
) {
  const { resolvedTheme } = useApp()
  const ref = useRef<HTMLDivElement>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const termRef = useRef<Terminal | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const sendRef = useRef<(obj: Record<string, unknown>) => void>(() => {})
  const sendResizeRef = useRef<() => void>(() => {})
  const toastTimerRef = useRef<number | null>(null)
  const toastClearTimerRef = useRef<number | null>(null)
  const lastToastRef = useRef<string>('')

  const targetKey = `${cluster}/${namespace}/${podName}/${container}/${preferredShell}`
  const [prevTargetKey, setPrevTargetKey] = useState<string>(targetKey)
  const [toastText, setToastText] = useState<string>('')
  const [toastVisible, setToastVisible] = useState<boolean>(false)
  const [connState, setConnState] = useState<ConnState>('connecting')
  const [activeShell, setActiveShell] = useState<'bash' | 'sh'>(() =>
    preferredShell === 'bash' || preferredShell === 'sh'
      ? preferredShell
      : (shellCache.get(`${cluster}/${namespace}/${podName}/${container}`) ?? 'bash'),
  )
  const [fontSize, setFontSize] = useState<number>(loadSavedFontSize)
  const [isFullscreen, setIsFullscreen] = useState<boolean>(false)
  const [pasteOpen, setPasteOpen] = useState<boolean>(false)
  const [pasteDraft, setPasteDraft] = useState<string>('')

  if (prevTargetKey !== targetKey) {
    setPrevTargetKey(targetKey)
    setConnState('connecting')
    setActiveShell(
      preferredShell === 'bash' || preferredShell === 'sh'
        ? preferredShell
        : (shellCache.get(`${cluster}/${namespace}/${podName}/${container}`) ?? 'bash'),
    )
    setToastVisible(false)
    setToastText('')
    setIsFullscreen(false)
    setPasteOpen(false)
    setPasteDraft('')
  }

  const onConnStateChangeRef = useRef(onConnStateChange)
  onConnStateChangeRef.current = onConnStateChange
  useEffect(() => {
    onConnStateChangeRef.current?.(connState)
  }, [connState])

  const initialThemeRef = useRef(resolvedTheme)
  initialThemeRef.current = resolvedTheme
  const initialFontSizeRef = useRef(fontSize)
  initialFontSizeRef.current = fontSize

  const isMac = isMacPlatform()

  const showToast = useCallback((msg: string, duration = 1200) => {
    const announced = msg === lastToastRef.current ? `${msg}\u00A0` : msg
    lastToastRef.current = announced
    setToastText(announced)
    setToastVisible(true)
    if (toastTimerRef.current !== null) {
      window.clearTimeout(toastTimerRef.current)
    }
    if (toastClearTimerRef.current !== null) {
      window.clearTimeout(toastClearTimerRef.current)
    }
    toastTimerRef.current = window.setTimeout(() => {
      toastTimerRef.current = null
      setToastVisible(false)
      toastClearTimerRef.current = window.setTimeout(() => {
        toastClearTimerRef.current = null
        setToastText('')
      }, 160)
    }, duration)
  }, [])

  useImperativeHandle(handleRef, () => ({
    sendInput: (data: string) => {
      const ws = wsRef.current
      if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ operation: 'stdin', data }))
    },
  }), [])

  useEffect(() => {
    if (!ref.current || !podName || !container) return
    lastToastRef.current = ''
    const term = new Terminal({
      fontSize: initialFontSizeRef.current,
      fontFamily: "'JetBrains Mono Variable', 'JetBrains Mono', monospace",
      cursorBlink: true,
      scrollback: 5000,
      theme: initialThemeRef.current === 'light' ? CDS_LIGHT_TERM_THEME : CDS_DARK_TERM_THEME,
    })
    termRef.current = term
    const fit = new FitAddon()
    fitRef.current = fit
    term.loadAddon(fit)
    term.open(ref.current)

    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'

    // 发送始终走当前连接（回退重连后 wsRef 指向新连接）
    const send = (obj: Record<string, unknown>) => {
      const ws = wsRef.current
      if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(obj))
    }
    const sendResize = () => send({ operation: 'resize', cols: term.cols, rows: term.rows })
    sendRef.current = send
    sendResizeRef.current = sendResize

    // /bin/bash 不存在的镜像（alpine 等）exec 立即失败：WS 建立后很快关闭且全程无 stdout。
    // 命中该特征时自动以 sh 重连一次（每会话仅一次），并写入 shellCache 供手动重连沿用。
    const cacheKey = `${cluster}/${namespace}/${podName}/${container}`
    const allowAutoFallback = preferredShell === 'auto'
    let fellBack = false
    let disposed = false

    const connect = async (shell: 'bash' | 'sh') => {
      setConnState('connecting')
      setActiveShell(shell)
      const q = new URLSearchParams({ pod_name: podName, container_name: container, namespace, cluster, shell })
      const rawUrl = `${proto}//${location.host}/ws?${q.toString()}`
      let wsUrl: string
      try {
        wsUrl = await withAuthTicket(rawUrl)
      } catch (err) {
        if (disposed) return
        setConnState('error')
        term.writeln(`\r\n\x1b[31m● ${(err as Error).message || '终端鉴权失败'}\x1b[0m`)
        return
      }
      if (disposed) return
      const ws = new WebSocket(wsUrl)
      wsRef.current = ws
      const startedAt = Date.now()
      let gotOutput = false
      let hadError = false

      ws.onopen = () => {
        setConnState('connected')
        term.writeln(`\x1b[32m● 已连接，正在打开 /bin/${shell} …\x1b[0m`)
        sendResize()
        term.focus()
      }
      ws.onmessage = (e) => {
        try {
          const m = JSON.parse(e.data as string)
          if (m.operation === 'stdout') {
            gotOutput = true
            term.write(m.data)
          } else if (m.operation === 'error') {
            // 服务端 exec 失败帧：绝不置 gotOutput=true，确保 /bin/bash -> /bin/sh 在 3s 内自动回退；
            // 若已回退或非自动回退模式或超过 3s，再向终端打印具体错误并标记 error 态。
            if (!allowAutoFallback || fellBack || shell !== 'bash' || Date.now() - startedAt >= 3000) {
              hadError = true
              setConnState('error')
              if (m.data) term.writeln(`\r\n\x1b[31m● ${String(m.data).trimEnd()}\x1b[0m`)
            }
          }
        } catch {
          /* 忽略非 JSON 帧 */
        }
      }
      ws.onclose = () => {
        // 回退判定：自动模式、当前是 bash、本会话未回退过、建连到关闭 < 3s、期间无任何 stdout 输出
        if (allowAutoFallback && !fellBack && shell === 'bash' && !gotOutput && Date.now() - startedAt < 3000) {
          fellBack = true
          shellCache.set(cacheKey, 'sh')
          term.writeln('\r\n\x1b[33m[kubea] /bin/bash 不可用，已回退到 /bin/sh\x1b[0m')
          void connect('sh')
          return
        }
        setConnState(hadError ? 'error' : 'closed')
        term.writeln('\r\n\x1b[33m● 连接已关闭\x1b[0m')
      }
      ws.onerror = () => {
        hadError = true
        setConnState('error')
        term.writeln('\r\n\x1b[31m● 连接错误（请确认后端 /ws 可达）\x1b[0m')
      }
    }

    const initialShell =
      preferredShell === 'bash' || preferredShell === 'sh'
        ? preferredShell
        : (shellCache.get(cacheKey) ?? 'bash')
    void connect(initialShell)

    const dataDisp = term.onData((d) => send({ operation: 'stdin', data: d }))

    // 绑定「Ctrl+V/Cmd+V/Shift+Insert 原生粘贴、选中即复制、Ctrl+C 有选区复制、右键按上下文智能粘贴」
    const pasteKeyLabel = isMac ? '⌘V' : 'Ctrl+V'
    const unbindClipboard = bindTerminalClipboard(ref.current, term, {
      onCopied: (charCount) => {
        showToast(`✓ 已复制 (${charCount} 字符)`)
      },
      onPasted: (charCount) => {
        showToast(`✓ 已粘贴 (${charCount} 字符)`)
      },
      onClipboardEmpty: () => {
        showToast('剪贴板暂无可粘贴文本', 1600)
      },
      onPasteDenied: () => {
        showToast(`剪贴板权限受限：请按 ${pasteKeyLabel} 或再次右键点击「粘贴」`, 2600)
      },
    })

    // 用 ResizeObserver 跟随容器尺寸变化重算行列数（覆盖初始布局、自适应高度、窗口缩放、HMR）。
    const refit = () => {
      try {
        fit.fit()
        sendResize()
      } catch {
        /* container 尚未布局 */
      }
    }
    const ro = new ResizeObserver(refit)
    ro.observe(ref.current)

    const ping = window.setInterval(() => send({ operation: 'ping' }), 20000)

    return () => {
      disposed = true
      if (toastTimerRef.current !== null) {
        window.clearTimeout(toastTimerRef.current)
        toastTimerRef.current = null
      }
      if (toastClearTimerRef.current !== null) {
        window.clearTimeout(toastClearTimerRef.current)
        toastClearTimerRef.current = null
      }
      unbindClipboard()
      window.clearInterval(ping)
      ro.disconnect()
      dataDisp.dispose()
      sendRef.current = () => {}
      sendResizeRef.current = () => {}
      fitRef.current = null
      const ws = wsRef.current
      wsRef.current = null
      if (ws) {
        // 卸载场景：先摘除回调，避免 close 事件写已销毁的 term 或误触发回退重连
        ws.onopen = null
        ws.onmessage = null
        ws.onclose = null
        ws.onerror = null
        try {
          ws.close()
        } catch {
          /* noop */
        }
      }
      termRef.current = null
      term.dispose()
    }
  }, [podName, container, namespace, cluster, preferredShell, showToast, isMac])

  // 动态响应明暗主题切换，无需重连 WebSocket
  useEffect(() => {
    if (termRef.current) {
      termRef.current.options.theme = resolvedTheme === 'light' ? CDS_LIGHT_TERM_THEME : CDS_DARK_TERM_THEME
    }
  }, [resolvedTheme])

  // 动态响应字号切换并持久化
  useEffect(() => {
    try {
      window.localStorage.setItem(FONT_SIZE_STORAGE_KEY, String(fontSize))
    } catch {
      // ignore storage quota errors
    }
    if (termRef.current) {
      termRef.current.options.fontSize = fontSize
      try {
        fitRef.current?.fit()
        sendResizeRef.current()
      } catch {
        // ignore before initial layout
      }
    }
  }, [fontSize])

  // 全屏状态同步至根节点（解除分栏遮罩与层叠上下文裁剪）并自动重算终端行列尺寸
  useEffect(() => {
    if (typeof document !== 'undefined') {
      if (isFullscreen) {
        document.documentElement.setAttribute('data-pod-terminal-fullscreen', 'true')
      } else {
        document.documentElement.removeAttribute('data-pod-terminal-fullscreen')
      }
    }
    const timer = window.setTimeout(() => {
      try {
        fitRef.current?.fit()
        sendResizeRef.current()
      } catch {
        // ignore
      }
    }, 50)
    return () => {
      window.clearTimeout(timer)
      if (typeof document !== 'undefined') {
        document.documentElement.removeAttribute('data-pod-terminal-fullscreen')
      }
    }
  }, [isFullscreen])

  // 打开安全粘贴浮层时的初始聚焦：Base UI Popover 默认聚焦浮层内第一个可聚焦元素，即文本域

  const closePastePopover = useCallback(() => {
    setPasteOpen(false)
    setPasteDraft('')
    termRef.current?.focus()
  }, [])

  const submitPasteDraft = useCallback(
    (withEnter: boolean) => {
      const term = termRef.current
      if (!term || !pasteDraft) return
      if (term.hasSelection()) {
        term.clearSelection()
      }
      pasteTextIntoTerminal(term, pasteDraft)
      if (withEnter) {
        sendRef.current({ operation: 'stdin', data: '\r' })
      }
      showToast(`✓ 已粘贴 (${pasteDraft.length} 字符)`)
      setPasteDraft('')
      setPasteOpen(false)
      term.focus()
    },
    [pasteDraft, showToast],
  )

  const handlePasteOpenChange = useCallback(
    (nextOpen: boolean) => {
      if (!nextOpen) {
        setPasteOpen(false)
        return
      }
      if (canUseDirectClipboardRead()) {
        void readSystemClipboard().then((res) => {
          const term = termRef.current
          if (!term) return
          if (res.status === 'ok') {
            if (term.hasSelection()) {
              term.clearSelection()
            }
            pasteTextIntoTerminal(term, res.text)
            term.focus()
            showToast(`✓ 已粘贴 (${res.text.length} 字符)`)
          } else if (res.status === 'empty') {
            term.focus()
            showToast('剪贴板暂无可粘贴文本', 1600)
          } else {
            setPasteOpen(true)
          }
        })
        return
      }
      setPasteOpen(true)
    },
    [showToast],
  )

  const handleClear = useCallback(() => {
    const term = termRef.current
    if (!term) return
    term.clear()
    term.focus()
  }, [])

  const cycleFontSize = useCallback(() => {
    setFontSize((prev) => {
      const idx = (FONT_SIZES as readonly number[]).indexOf(prev)
      return FONT_SIZES[(idx + 1) % FONT_SIZES.length]
    })
  }, [])

  const statusKind: StatusDotKind =
    connState === 'connected'
      ? 'ready'
      : connState === 'connecting'
        ? 'running'
        : connState === 'error'
          ? 'error'
          : 'warning'

  const statusText =
    connState === 'connected'
      ? `已连接 · /bin/${activeShell}`
      : connState === 'connecting'
        ? '连接中…'
        : connState === 'error'
          ? '连接错误'
          : '连接已关闭'

  const shortcutHint = isMac ? '选中复制 · ⌘V / 右键粘贴' : '选中复制 · Ctrl+V / 右键粘贴'
  const shortcutTooltip = isMac
    ? '左键划选自动复制；⌘V / Shift+Insert 粘贴系统剪贴板；HTTPS 右键直贴，HTTP 右键弹出菜单点「粘贴」；vim/tmux 中可按住 Shift+右键'
    : '左键划选自动复制；Ctrl+C（有选区）复制、无选区发送 Ctrl+C 中断；Ctrl+V / Shift+Insert 粘贴系统剪贴板；HTTPS 右键直贴，HTTP 右键弹出菜单点「粘贴」；vim/tmux 中可按住 Shift+右键'

  const pastePopoverContent = (
    <div
      onKeyDown={(e) => {
        if (e.nativeEvent.isComposing || e.keyCode === 229) return
        if (e.key === 'Escape') {
          e.preventDefault()
          e.stopPropagation()
          closePastePopover()
        }
      }}
    >
      <Text type="secondary" size="footnote" className="mb-1.5 block">
        粘贴外部文本到终端光标（支持多行预览，{isMac ? '⌘+Enter' : 'Ctrl+Enter'} 粘贴并回车）
      </Text>
      <Textarea
        rows={4}
        aria-label="粘贴到终端的文本"
        value={pasteDraft}
        onChange={(e) => setPasteDraft(e.target.value)}
        placeholder={`在此按 ${isMac ? '⌘V' : 'Ctrl+V'} 或右键粘贴外部内容…`}
        className="font-mono text-footnote"
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing || e.keyCode === 229) return
          if (e.key === 'Escape') {
            e.preventDefault()
            e.stopPropagation()
            closePastePopover()
            return
          }
          if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && pasteDraft) {
            e.preventDefault()
            submitPasteDraft(true)
          }
        }}
      />
      <div className="mt-2 flex justify-end gap-1.5">
        <CdsButton size="sm" onClick={closePastePopover}>
          取消
        </CdsButton>
        <CdsButton size="sm" variant="tinted" disabled={!pasteDraft} onClick={() => submitPasteDraft(false)}>
          粘贴到光标
        </CdsButton>
        <CdsButton size="sm" icon={<CornerDownLeft size="1em" />} disabled={!pasteDraft} onClick={() => submitPasteDraft(true)}>
          粘贴并回车
        </CdsButton>
      </div>
    </div>
  )

  return (
    <MorphSurface
      expanded={isFullscreen}
      onExpandedChange={setIsFullscreen}
      showToggle={false}
      title={`终端 · ${podName} (${container})`}
      className={fillHeight ? 'flex h-full min-h-[280px] flex-1 flex-col' : undefined}
      expandedClassName="inset-0 rounded-none"
    >
      <div
        className="cds-sandbox"
        data-pod-terminal-fullscreen={isFullscreen ? 'true' : undefined}
        style={{
          position: 'relative',
          height: isFullscreen ? '100%' : fillHeight ? '100%' : 'calc(100vh - 230px)',
          minHeight: isFullscreen ? undefined : fillHeight ? 280 : 460,
          flex: isFullscreen || fillHeight ? 1 : undefined,
          borderRadius: isFullscreen ? 0 : undefined,
          display: 'flex',
          flexDirection: 'column',
        }}
      >
      {/* 终端内嵌轻量工作站工具栏（单闭合边框，无主 CTA 按钮） */}
      <div
        className="cds-toolbar-container"
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 8,
          padding: '4px 10px',
          background: 'var(--cds-surface-3)',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          flexShrink: 0,
        }}
      >
        <div className="flex min-w-0 items-center gap-2">
          <StatusDot kind={statusKind} />
          <Text size="footnote" type="secondary" className="whitespace-nowrap">
            {statusText}
          </Text>
          <SimpleTooltip title={shortcutTooltip}>
            <span
              className="cds-aux-shortcut"
              style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', whiteSpace: 'nowrap', cursor: 'help' }}
            >
              {shortcutHint}
            </span>
          </SimpleTooltip>
        </div>

        <div className="flex shrink-0 items-center gap-0.5">
          <Popover open={pasteOpen} onOpenChange={handlePasteOpenChange}>
            <SimpleTooltip title="从剪贴板粘贴（HTTP 下打开安全多行粘贴框）">
              <PopoverTrigger
                render={
                  <CdsButton aria-label="粘贴" variant="ghost" size="xs" icon={<ClipboardPaste size="1em" />}>
                    <span className="cds-btn-label-collapsible">粘贴</span>
                  </CdsButton>
                }
              />
            </SimpleTooltip>
            {/* finalFocus={false}：关闭后焦点由 closePastePopover 交还给终端，不让 Base UI 抢回触发钮 */}
            <PopoverContent side="bottom" align="end" finalFocus={false} className="w-[360px] max-w-[calc(100vw-48px)]">
              {pastePopoverContent}
            </PopoverContent>
          </Popover>
          <SimpleTooltip title="清屏">
            <CdsButton aria-label="清屏" variant="ghost" size="xs" icon={<Eraser size={14} />} onClick={handleClear} />
          </SimpleTooltip>
          <SimpleTooltip title="循环切换终端字号 (12–18px)">
            <CdsButton aria-label="调整终端字号" variant="ghost" size="xs" icon={<Type size="1em" />} onClick={cycleFontSize}>
              <Mono style={{ fontSize: 11 }}>{fontSize}px</Mono>
            </CdsButton>
          </SimpleTooltip>
          <SimpleTooltip title={isFullscreen ? '退出全屏' : '全屏终端'}>
            <CdsButton
              aria-label={isFullscreen ? '退出全屏' : '全屏终端'}
              variant="ghost"
              size="xs"
              icon={isFullscreen ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
              onClick={() => setIsFullscreen((v) => !v)}
            />
          </SimpleTooltip>
        </div>
      </div>

      {/* 终端视口与常驻无障碍反馈胶囊 */}
      <div
        style={{
          position: 'relative',
          flex: 1,
          minHeight: 0,
          background: resolvedTheme === 'light' ? '#f9f9f7' : '#0b0b0b',
        }}
      >
        <div
          role="status"
          aria-live="polite"
          style={{
            position: 'absolute',
            top: 10,
            right: 14,
            zIndex: 10,
            padding: '4px 10px',
            borderRadius: 999,
            background: 'var(--cds-surface-popover)',
            boxShadow: 'var(--cds-shadow-popover)',
            color: 'var(--cds-text-primary)',
            fontSize: 12,
            fontWeight: 500,
            pointerEvents: 'none',
            opacity: toastVisible ? 1 : 0,
            transition: 'opacity 140ms var(--cds-ease-swift)',
          }}
        >
          {toastText}
        </div>
        <div
          ref={ref}
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) {
              termRef.current?.focus()
            }
          }}
          style={{
            width: '100%',
            height: '100%',
            padding: 8,
          }}
        />
      </div>
    </div>
    </MorphSurface>
  )
})
