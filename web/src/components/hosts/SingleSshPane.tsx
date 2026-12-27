// 单个 SSH 终端面板（xterm + WebSocket）。来自 595661a 的 HostTerminalWorkbench.tsx 第 124-413 行：
// xterm / WebSocket / 剪贴板逻辑逐字搬来，只有高危拦截横幅里的 antd Button / Flex / WarningFilled 换成 shadcn 写法。
import { useCallback, useEffect, useRef, useState } from 'react'
import { TriangleAlert } from 'lucide-react'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { buildHostSshWsUrl } from '../../api/hosts'
import { useApp } from '../../context/AppContext'
import { CdsButton, Mono, ReadonlyDisabled } from '../ui'
import { bindTerminalClipboard } from '../../lib/terminalClipboard'
import { ANSI_STRIP_REGEX, CDS_DARK_TERM_THEME, CDS_LIGHT_TERM_THEME } from './terminalShared'
import type { SessionRuntimeHandle, TerminalSessionTab } from './terminalShared'

interface SingleSshPaneProps {
  session: TerminalSessionTab
  fontSize: number
  isBroadcastOn: boolean
  onBroadcastInput: (fromTabId: string, data: string) => void
  onUpdateSession: (tabId: string, patch: Partial<TerminalSessionTab>) => void
  registerHandle: (tabId: string, handle: SessionRuntimeHandle | null) => void
}

export function SingleSshPane({
  session,
  fontSize,
  isBroadcastOn,
  onBroadcastInput,
  onUpdateSession,
  registerHandle,
}: SingleSshPaneProps) {
  const { resolvedTheme } = useApp()
  const containerRef = useRef<HTMLDivElement | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const termRef = useRef<Terminal | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const plainBufRef = useRef<string>('')
  const toastTimerRef = useRef<number | null>(null)
  const toastClearTimerRef = useRef<number | null>(null)
  const lastToastRef = useRef<string>('')
  const [toastText, setToastText] = useState<string>('')
  const [toastVisible, setToastVisible] = useState<boolean>(false)

  const showToast = useCallback((msg: string, duration = 1200) => {
    const announced = msg === lastToastRef.current ? `${msg}\u00A0` : msg
    lastToastRef.current = announced
    setToastText(announced)
    setToastVisible(true)
    if (toastTimerRef.current !== null) window.clearTimeout(toastTimerRef.current)
    if (toastClearTimerRef.current !== null) window.clearTimeout(toastClearTimerRef.current)
    toastTimerRef.current = window.setTimeout(() => {
      toastTimerRef.current = null
      setToastVisible(false)
      toastClearTimerRef.current = window.setTimeout(() => {
        toastClearTimerRef.current = null
        setToastText('')
      }, 160)
    }, duration)
  }, [])

  const broadcastRef = useRef({ isBroadcastOn, onBroadcastInput })
  const updateSessionRef = useRef(onUpdateSession)

  useEffect(() => {
    broadcastRef.current = { isBroadcastOn, onBroadcastInput }
    updateSessionRef.current = onUpdateSession
  }, [isBroadcastOn, onBroadcastInput, onUpdateSession])

  useEffect(() => {
    if (!containerRef.current) return
    const term = new Terminal({
      fontSize,
      fontFamily: "'JetBrains Mono Variable', 'JetBrains Mono', monospace",
      cursorBlink: true,
      scrollback: 5000,
      theme: resolvedTheme === 'light' ? CDS_LIGHT_TERM_THEME : CDS_DARK_TERM_THEME,
    })
    const fit = new FitAddon()
    term.loadAddon(fit)
    term.open(containerRef.current)
    termRef.current = term
    fitRef.current = fit

    try {
      fit.fit()
    } catch {
      // ignore
    }

    let disposed = false
    let activeWs: WebSocket | null = null
    const sendFrame = (payload: Record<string, unknown>): boolean => {
      const cur = activeWs ?? wsRef.current
      if (cur && cur.readyState === WebSocket.OPEN) { cur.send(JSON.stringify(payload)); return true }
      return false
    }
    void buildHostSshWsUrl(session.host.id, term.cols || 120, term.rows || 32)
      .then((wsUrl) => {
        if (disposed) return
        const ws = new WebSocket(wsUrl)
        activeWs = ws
        wsRef.current = ws
        ws.onopen = () => {
          updateSessionRef.current(session.tabId, { status: 'connected', blockedCmd: null })
          sendFrame({ operation: 'resize', cols: term.cols, rows: term.rows })
          term.focus()
        }
        ws.onmessage = (ev) => {
          try {
            const msg = JSON.parse(ev.data as string) as {
              operation: string; data?: string; command?: string; reason?: string; ssh_user?: string
            }
            if (msg.operation === 'stdout' && typeof msg.data === 'string') {
              term.write(msg.data)
              const plain = msg.data.replace(ANSI_STRIP_REGEX, '')
              if (plain) plainBufRef.current = (plainBufRef.current + plain).slice(-65536)
            } else if (msg.operation === 'meta') {
              updateSessionRef.current(session.tabId, { status: 'connected', sshUser: msg.ssh_user })
            } else if (msg.operation === 'cmd_blocked') {
              updateSessionRef.current(session.tabId, {
                blockedCmd: { command: msg.command ?? msg.data ?? '', reason: msg.reason ?? '命中高危命令拦截规则' },
              })
            }
          } catch { /* ignore malformed frame */ }
        }
        ws.onclose = () => updateSessionRef.current(session.tabId, { status: 'closed' })
        ws.onerror = () => updateSessionRef.current(session.tabId, { status: 'error' })
      })
      .catch((err) => {
        if (disposed) return
        term.writeln(`\r\n\x1b[31m● ${(err as Error).message || 'SSH 鉴权失败'}\x1b[0m`)
        updateSessionRef.current(session.tabId, { status: 'error' })
      })

    const pingTimer = window.setInterval(() => {
      sendFrame({ operation: 'ping' })
    }, 25000)

    const dataDispose = term.onData((data) => {
      sendFrame({ operation: 'stdin', data })
      if (broadcastRef.current.isBroadcastOn) {
        broadcastRef.current.onBroadcastInput(session.tabId, data)
      }
    })

    // 绑定「Ctrl+V/Cmd+V/Shift+Insert 原生粘贴、选中即复制、Ctrl+C 有选区复制、右键智能粘贴」
    const unbindClipboard = bindTerminalClipboard(containerRef.current, term, {
      onCopied: (charCount) => showToast(`✓ 已复制 (${charCount} 字符)`),
      onPasted: (charCount) => showToast(`✓ 已粘贴 (${charCount} 字符)`),
      onClipboardEmpty: () => showToast('剪贴板暂无可粘贴文本', 1600),
      onPasteDenied: () => showToast('剪贴板权限受限：请按 Ctrl+V / ⌘V 或再次右键点击「粘贴」', 2600),
    })

    const refit = () => {
      try {
        fit.fit()
        sendFrame({ operation: 'resize', cols: term.cols, rows: term.rows })
      } catch {
        // ignore
      }
    }
    const ro = new ResizeObserver(refit)
    ro.observe(containerRef.current)

    registerHandle(session.tabId, {
      sendStdin: (data: string) => sendFrame({ operation: 'stdin', data }),
      confirmBlocked: () => {
        sendFrame({ operation: 'confirm_cmd' })
        updateSessionRef.current(session.tabId, { blockedCmd: null })
      },
      cancelBlocked: () => {
        sendFrame({ operation: 'cancel_cmd' })
        updateSessionRef.current(session.tabId, { blockedCmd: null })
      },
      clear: () => {
        term.clear()
        plainBufRef.current = ''
      },
      getPlainBuffer: () => plainBufRef.current,
      setFontSize: (newSize: number) => {
        term.options.fontSize = newSize
        refit()
      },
      fit: refit,
    })

    return () => {
      disposed = true
      if (toastTimerRef.current !== null) window.clearTimeout(toastTimerRef.current)
      if (toastClearTimerRef.current !== null) window.clearTimeout(toastClearTimerRef.current)
      unbindClipboard()
      registerHandle(session.tabId, null)
      window.clearInterval(pingTimer)
      ro.disconnect()
      dataDispose.dispose()
      activeWs?.close()
      if (wsRef.current === activeWs) wsRef.current = null
      term.dispose()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [session.tabId, session.host.id, session.reconnectSeq])

  useEffect(() => {
    if (termRef.current) {
      termRef.current.options.theme = resolvedTheme === 'light' ? CDS_LIGHT_TERM_THEME : CDS_DARK_TERM_THEME
    }
  }, [resolvedTheme])

  useEffect(() => {
    if (termRef.current && fitRef.current) {
      termRef.current.options.fontSize = fontSize
      try {
        fitRef.current.fit()
      } catch {
        // ignore
      }
    }
  }, [fontSize])

  return (
    <div style={{ position: 'relative', width: '100%', height: '100%', display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0 }}>
      {/* 右上角非遮挡轻量剪贴板状态胶囊（常驻 live region + opacity 渐隐） */}
      <div
        role="status"
        aria-live="polite"
        style={{
          position: 'absolute', top: 10, right: 14, zIndex: 10,
          padding: '4px 10px', borderRadius: 999,
          background: 'var(--cds-surface-popover)', boxShadow: 'var(--cds-shadow-popover)',
          color: 'var(--cds-text-primary)', fontSize: 12, fontWeight: 500,
          pointerEvents: 'none', opacity: toastVisible ? 1 : 0,
          transition: 'opacity 140ms var(--cds-ease-swift)',
        }}
      >
        {toastText}
      </div>

      {/* 高危命令实时拦截确认横幅 */}
      {session.blockedCmd && (
        <div
          style={{
            padding: '10px 14px',
            background: 'var(--cds-tint-error)',
            borderBottom: '1px solid var(--cds-error)',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 12,
            flexWrap: 'wrap',
            zIndex: 5,
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0, flex: 1 }}>
            <TriangleAlert size={16} aria-hidden="true" style={{ color: 'var(--cds-error)', flexShrink: 0 }} />
            <div style={{ minWidth: 0 }}>
              <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-error)' }}>
                {session.blockedCmd.reason}
              </div>
              <div style={{ fontSize: 12, color: 'var(--cds-text-primary)', marginTop: 2 }}>
                已拦截待执行命令：<Mono>{session.blockedCmd.command}</Mono>
              </div>
            </div>
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            {/* 取消执行只发 cancel_cmd，不会让命令执行：只读账号也可点 */}
            <CdsButton
              size="xs"
              variant="secondary"
              onClick={() => {
                if (wsRef.current?.readyState === WebSocket.OPEN) {
                  wsRef.current.send(JSON.stringify({ operation: 'cancel_cmd' }))
                }
                onUpdateSession(session.tabId, { blockedCmd: null })
              }}
            >
              取消执行 (Ctrl+C)
            </CdsButton>
            {/* 二次确认会让被拦截的命令真正执行：只读账号锁住（迁移前无此锁，R4-HST 收紧） */}
            <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
              <CdsButton
                size="xs"
                variant="danger"
                onClick={() => {
                  if (wsRef.current?.readyState === WebSocket.OPEN) {
                    wsRef.current.send(JSON.stringify({ operation: 'confirm_cmd' }))
                  }
                  onUpdateSession(session.tabId, { blockedCmd: null })
                }}
              >
                二次确认强行执行
              </CdsButton>
            </ReadonlyDisabled>
          </div>
        </div>
      )}

      <div
        ref={containerRef}
        style={{
          flex: 1,
          minHeight: 0,
          padding: 6,
          background: resolvedTheme === 'light' ? '#f9f9f7' : '#0b0b0b',
        }}
      />
    </div>
  )
}
