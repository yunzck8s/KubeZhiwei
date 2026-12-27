import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Columns2,
  Eraser,
  FolderOpen,
  Maximize2,
  Minimize2,
  PanelLeftOpen,
  RefreshCw,
  Rows2,
  Search,
  Send,
  SquareTerminal,
  Type,
  Unplug,
  X,
  Zap,
} from 'lucide-react'
import { listQuickCommands } from '../../api/hosts'
import type { HostAsset, HostQuickCommand } from '../../api/hosts'
import { useApi } from '../../hooks/useApi'
import { CdsButton, EmptyState, Mono, ReadonlyDisabled, SegmentedControl, SplitWorkbench, Dot } from '../ui'
import { Badge } from '../ui/badge'
import { Checkbox } from '../ui/checkbox'
import { Input } from '../ui/input'
import { Select } from '../ui/select'
import { SimpleTooltip } from '../ui/tooltip'
import { useMessage } from '../ui/use-message'
import { HostSftpPanel } from './HostSftpPanel'
import { HostTree } from './HostTree'
import { QuickCommandDialog, QuickCommandsPanel } from './QuickCommandsPanel'
import { SingleSshPane } from './SingleSshPane'
import type { RightToolTab, SessionRuntimeHandle, SplitMode, TerminalSessionTab } from './terminalShared'

export type { TerminalSessionTab } from './terminalShared'

let nextTerminalTabSeq = 0

export interface HostTerminalWorkbenchProps {
  hosts: HostAsset[]
  pendingConnectHost: { host: HostAsset; seq: number; openSftp?: boolean } | null
  visible: boolean
}

export function HostTerminalWorkbench({ hosts, pendingConnectHost, visible }: HostTerminalWorkbenchProps) {
  const message = useMessage()
  const workbenchRef = useRef<HTMLDivElement | null>(null)
  const handlesRef = useRef<Map<string, SessionRuntimeHandle>>(new Map())
  const lastSeqRef = useRef<number>(0)

  const [leftCollapsed, setLeftCollapsed] = useState<boolean>(false)
  const [hostSearch, setHostSearch] = useState<string>('')
  const [sessions, setSessions] = useState<TerminalSessionTab[]>([])
  const [activeTabId, setActiveTabId] = useState<string>('')
  const [secondaryTabId, setSecondaryTabId] = useState<string>('')
  const [splitMode, setSplitMode] = useState<SplitMode>('single')
  const [fontSize, setFontSize] = useState<number>(13)
  const [isFullscreen, setIsFullscreen] = useState<boolean>(false)
  const [viPasteMap, setViPasteMap] = useState<Record<string, boolean>>({})

  // 广播模式与批量命令输入
  const [broadcastEnabled, setBroadcastEnabled] = useState<boolean>(false)
  const [broadcastTargets, setBroadcastTargets] = useState<string[]>([])
  const [broadcastCmdInput, setBroadcastCmdInput] = useState<string>('')

  // 终端内关键字搜索
  const [searchBarOpen, setSearchBarOpen] = useState<boolean>(false)
  const [termSearchQuery, setTermSearchQuery] = useState<string>('')
  const [searchMatches, setSearchMatches] = useState<{ lineNumber: number; text: string }[]>([])

  // 右侧抽屉：SFTP 文件管理 & 快捷排障命令（默认收起，仅点击 SFTP 时展开）
  const [rightOpen, setRightOpen] = useState<boolean>(false)
  const [rightTab, setRightTab] = useState<RightToolTab>('sftp')

  // 快捷命令库状态：搜索词留在这里（切换右栏页签不丢），弹窗每次打开换 key 重置草稿
  const [qcSearch, setQcSearch] = useState<string>('')
  const [qcDialog, setQcDialog] = useState<{ open: boolean; editing: HostQuickCommand | null; seq: number }>({
    open: false,
    editing: null,
    seq: 0,
  })

  const qcQuery = useApi(() => listQuickCommands(), [], { resetKey: 'quick-commands' })
  const quickCommands = useMemo(() => qcQuery.data?.items ?? [], [qcQuery.data])

  const openHostSession = useCallback((host: HostAsset, openSftp?: boolean) => {
    nextTerminalTabSeq += 1
    const tabId = `ssh-${host.id}-${nextTerminalTabSeq}`
    const newTab: TerminalSessionTab = {
      tabId,
      host,
      status: 'connecting',
      reconnectSeq: 0,
    }
    setSessions((prev) => [...prev, newTab])
    setSecondaryTabId((prevSec) => prevSec || tabId)
    setActiveTabId(tabId)
    setBroadcastTargets((prev) => (prev.includes(tabId) ? prev : [...prev, tabId]))
    if (openSftp) {
      setRightOpen(true)
      setRightTab('sftp')
    }
  }, [])

  useEffect(() => {
    if (pendingConnectHost && pendingConnectHost.seq !== lastSeqRef.current) {
      lastSeqRef.current = pendingConnectHost.seq
      openHostSession(pendingConnectHost.host, pendingConnectHost.openSftp)
    }
  }, [pendingConnectHost, openHostSession])

  // 当切回终端 Tab 或切换分屏/全屏时自动重算所有终端行列尺寸
  useEffect(() => {
    if (!visible) return
    const timer = window.setTimeout(() => {
      handlesRef.current.forEach((h) => h.fit())
    }, 60)
    return () => window.clearTimeout(timer)
  }, [visible, splitMode, rightOpen, leftCollapsed, isFullscreen])

  const registerHandle = useCallback((tabId: string, handle: SessionRuntimeHandle | null) => {
    if (handle) {
      handlesRef.current.set(tabId, handle)
    } else {
      handlesRef.current.delete(tabId)
    }
  }, [])

  const updateSession = useCallback((tabId: string, patch: Partial<TerminalSessionTab>) => {
    setSessions((prev) => prev.map((s) => (s.tabId === tabId ? { ...s, ...patch } : s)))
  }, [])

  const closeSession = useCallback(
    (tabId: string) => {
      setSessions((prev) => {
        const next = prev.filter((s) => s.tabId !== tabId)
        if (activeTabId === tabId) {
          setActiveTabId(next[next.length - 1]?.tabId ?? '')
        }
        if (secondaryTabId === tabId) {
          setSecondaryTabId(next[0]?.tabId ?? '')
        }
        return next
      })
      setBroadcastTargets((prev) => prev.filter((id) => id !== tabId))
    },
    [activeTabId, secondaryTabId],
  )

  const handleBroadcastFromPane = useCallback(
    (fromTabId: string, data: string) => {
      if (!broadcastEnabled) return
      for (const targetId of broadcastTargets) {
        if (targetId === fromTabId) continue
        handlesRef.current.get(targetId)?.sendStdin(data)
      }
    },
    [broadcastEnabled, broadcastTargets],
  )

  const injectCommandToActiveOrBroadcast = useCallback(
    (rawCmd: string) => {
      const cmdWithNewline = rawCmd.endsWith('\r') || rawCmd.endsWith('\n') ? rawCmd : `${rawCmd}\r`
      if (broadcastEnabled && broadcastTargets.length > 0) {
        let count = 0
        for (const tid of broadcastTargets) {
          const h = handlesRef.current.get(tid)
          if (h && h.sendStdin(cmdWithNewline)) {
            count++
          }
        }
        if (count > 0) {
          message.success(`已向 ${count} 个已连接广播终端发送指令`)
        } else {
          message.warning('勾选的广播终端均未处于已连接状态')
        }
        return
      }
      if (!activeTabId) {
        message.warning('请先连接一台主机终端')
        return
      }
      const sent = handlesRef.current.get(activeTabId)?.sendStdin(cmdWithNewline)
      if (!sent) {
        message.warning('当前终端未处于已连接状态')
      }
    },
    [activeTabId, broadcastEnabled, broadcastTargets, message],
  )

  const activeSession = useMemo(
    () => sessions.find((s) => s.tabId === activeTabId) ?? sessions[0] ?? null,
    [sessions, activeTabId],
  )

  const secondarySession = useMemo(() => {
    if (splitMode === 'single' || sessions.length < 2) return null
    const candidate = sessions.find((s) => s.tabId === secondaryTabId && s.tabId !== activeSession?.tabId)
    return candidate ?? sessions.find((s) => s.tabId !== activeSession?.tabId) ?? null
  }, [activeSession, secondaryTabId, sessions, splitMode])

  // 按分组整理左侧主机树
  const groupedHosts = useMemo(() => {
    const q = hostSearch.trim().toLowerCase()
    const map = new Map<string, HostAsset[]>()
    for (const h of hosts) {
      if (
        q &&
        !h.name.toLowerCase().includes(q) &&
        !h.ip.toLowerCase().includes(q) &&
        !(h.group || '').toLowerCase().includes(q)
      ) {
        continue
      }
      const g = h.group || '默认分组'
      const arr = map.get(g) ?? []
      arr.push(h)
      map.set(g, arr)
    }
    return Array.from(map.entries())
  }, [hosts, hostSearch])

  const handleTermSearchChange = useCallback(
    (nextQuery: string) => {
      setTermSearchQuery(nextQuery)
      const q = nextQuery.trim()
      if (!q || !activeSession) {
        setSearchMatches([])
        return
      }
      const buf = handlesRef.current.get(activeSession.tabId)?.getPlainBuffer() ?? ''
      if (!buf) {
        setSearchMatches([])
        return
      }
      const lines = buf.split('\n')
      const lowerQ = q.toLowerCase()
      const matches = lines
        .map((line, idx) => ({ lineNumber: idx + 1, text: line.trim() }))
        .filter((item) => item.text.toLowerCase().includes(lowerQ))
        .slice(-15)
      setSearchMatches(matches)
    },
    [activeSession],
  )

  // 过滤快捷命令
  const filteredQuickCmds = useMemo(() => {
    const q = qcSearch.trim().toLowerCase()
    if (!q) return quickCommands
    return quickCommands.filter(
      (c) =>
        c.name.toLowerCase().includes(q) ||
        c.command.toLowerCase().includes(q) ||
        c.category.toLowerCase().includes(q),
    )
  }, [qcSearch, quickCommands])

  const toggleFullscreen = () => {
    setIsFullscreen((prev) => !prev)
  }

  const isViPasteOn = Boolean(activeSession && viPasteMap[activeSession.tabId])

  const handleToggleViPaste = () => {
    if (!activeSession) {
      message.warning('请先连接一台主机终端')
      return
    }
    const next = !isViPasteOn
    const handle = handlesRef.current.get(activeSession.tabId)
    if (!handle) return
    if (next) {
      const ok = handle.sendStdin('\x1b:set paste\ri')
      if (ok) {
        setViPasteMap((prev) => ({ ...prev, [activeSession.tabId]: true }))
        message.success('已向当前 vi/vim 开启 :set paste 并进入插入模式，右键粘贴将保留全部原始缩进')
      } else {
        message.warning('当前终端未处于已连接状态')
      }
    } else {
      const ok = handle.sendStdin('\x1b:set nopaste\r')
      if (ok) {
        setViPasteMap((prev) => ({ ...prev, [activeSession.tabId]: false }))
        message.info('已关闭 Vi paste 模式 (:set nopaste)')
      }
    }
  }

  const sendBroadcastInput = () => {
    if (!broadcastCmdInput.trim()) return
    injectCommandToActiveOrBroadcast(broadcastCmdInput)
    setBroadcastCmdInput('')
  }

  const leftCenterContent = (
    <div style={{ display: 'flex', flex: 1, width: '100%', height: '100%', minHeight: 0, overflow: 'hidden' }}>
      {/* 左侧主机快速连接树 */}
      {!leftCollapsed && (
        <HostTree
          hostCount={hosts.length}
          groups={groupedHosts}
          search={hostSearch}
          onSearchChange={setHostSearch}
          activeHostId={activeSession?.host.id}
          onOpen={(h) => openHostSession(h)}
          onCollapse={() => setLeftCollapsed(true)}
        />
      )}

      {/* 中央多标签 / 分屏 WebSSH 终端工作区 */}
      <div style={{ flex: 1, display: 'flex', flexDirection: 'column', minWidth: 0, minHeight: 0 }}>
        {/* 顶部会话标签与控制栏 */}
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 8,
            padding: '6px 10px',
            background: 'var(--cds-surface-2)',
            borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            flexWrap: 'wrap',
          }}
        >
          {/* 会话标签条 */}
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flex: '1 1 240px', minWidth: 0, overflowX: 'auto' }}>
            {leftCollapsed && (
              <SimpleTooltip title="展开左侧主机树">
                <CdsButton
                  aria-label="展开左侧主机树"
                  size="xs"
                  variant="ghost"
                  icon={<PanelLeftOpen size={14} aria-hidden="true" />}
                  onClick={() => setLeftCollapsed(false)}
                />
              </SimpleTooltip>
            )}
            {sessions.length === 0 ? (
              <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>点击左侧任意主机即可建立加密 WebSSH 会话</span>
            ) : (
              sessions.map((s) => {
                const active = s.tabId === activeSession?.tabId
                const statusColor =
                  s.status === 'connected'
                    ? 'var(--cds-success)'
                    : s.status === 'connecting'
                      ? 'var(--cds-warning)'
                      : 'var(--cds-error)'
                return (
                  <div
                    key={s.tabId}
                    onClick={() => setActiveTabId(s.tabId)}
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: 6,
                      height: 28,
                      padding: '0 6px 0 10px',
                      borderRadius: 6,
                      background: active ? 'var(--cds-surface-3)' : 'var(--cds-surface-1)',
                      boxShadow: active ? 'var(--cds-sandbox-shadow)' : 'none',
                      cursor: 'pointer',
                      flexShrink: 0,
                    }}
                  >
                    {broadcastEnabled && (
                      <Checkbox
                        aria-label={`广播目标 ${s.host.name}`}
                        checked={broadcastTargets.includes(s.tabId)}
                        onClick={(e) => e.stopPropagation()}
                        onCheckedChange={(checked) => {
                          setBroadcastTargets((prev) =>
                            checked ? [...prev, s.tabId] : prev.filter((id) => id !== s.tabId),
                          )
                        }}
                      />
                    )}
                    <button
                      type="button"
                      aria-pressed={active}
                      style={{ display: 'inline-flex', alignItems: 'center', gap: 6, background: 'transparent', border: 'none', padding: 0, color: 'inherit', cursor: 'inherit' }}
                    >
                      <Dot color={statusColor} />
                      <span
                        style={{
                          fontSize: 12,
                          fontWeight: active ? 600 : 400,
                          color: active ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
                        }}
                      >
                        {s.host.name}
                      </span>
                      <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{s.host.ip}</Mono>
                    </button>
                    {/* 重新连接会重新建立 SSH 会话：只读账号锁住（迁移前无此锁，R4-HST 收紧） */}
                    <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
                      <SimpleTooltip title="重新连接此会话">
                        <CdsButton
                          aria-label="重新连接此会话"
                          size="xxs"
                          variant="ghost"
                          icon={<RefreshCw size={11} aria-hidden="true" />}
                          onClick={(e) => {
                            e.stopPropagation()
                            updateSession(s.tabId, {
                              status: 'connecting',
                              reconnectSeq: s.reconnectSeq + 1,
                              blockedCmd: null,
                            })
                          }}
                        />
                      </SimpleTooltip>
                    </ReadonlyDisabled>
                    <CdsButton
                      aria-label="关闭此会话"
                      size="xxs"
                      variant="ghost"
                      icon={<X size={11} aria-hidden="true" />}
                      onClick={(e) => {
                        e.stopPropagation()
                        closeSession(s.tabId)
                      }}
                    />
                  </div>
                )
              })
            )}
          </div>

          {/* 右侧终端工具按钮组 */}
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'flex-end', flexWrap: 'wrap', gap: 6, maxWidth: '100%' }}>
            <SegmentedControl<SplitMode>
              size="sm"
              value={splitMode}
              onChange={(mode) => setSplitMode(mode)}
              options={[
                { value: 'single', label: '单屏', icon: <SquareTerminal size={14} aria-hidden="true" /> },
                { value: 'vsplit', label: '左右分屏', icon: <Columns2 size={14} aria-hidden="true" /> },
                { value: 'hsplit', label: '上下分屏', icon: <Rows2 size={14} aria-hidden="true" /> },
              ]}
            />
            {splitMode !== 'single' && sessions.length >= 2 && (
              <div style={{ width: 145 }}>
                <Select
                  size="sm"
                  aria-label="分屏的第二个终端"
                  value={secondarySession?.tabId ?? null}
                  onValueChange={(val) => {
                    if (val) setSecondaryTabId(val)
                  }}
                  options={sessions
                    .filter((s) => s.tabId !== activeSession?.tabId)
                    .map((s) => ({
                      value: s.tabId,
                      label: `${s.host.name} (${s.host.ip})`,
                    }))}
                />
              </div>
            )}
            {/* 广播会把输入同步发给所有勾选的终端：只读账号锁住（迁移前无此锁，R4-HST 收紧） */}
            <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
              <SimpleTooltip title="开启后输入命令将同步广播至所有勾选的终端会话">
                <CdsButton
                  size="xs"
                  variant={broadcastEnabled ? 'primary' : 'secondary'}
                  icon={<Send size={14} aria-hidden="true" />}
                  onClick={() => {
                    const next = !broadcastEnabled
                    setBroadcastEnabled(next)
                    if (next && broadcastTargets.length === 0) {
                      setBroadcastTargets(sessions.map((s) => s.tabId))
                    }
                  }}
                >
                  广播{broadcastEnabled ? ` (${broadcastTargets.length})` : ''}
                </CdsButton>
              </SimpleTooltip>
            </ReadonlyDisabled>
            {/* Vi 粘贴保护会向终端发送 :set paste：同样锁住 */}
            <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
              <SimpleTooltip title="针对不支持自动括号粘贴的老旧精简版 /bin/vi，一键发送 :set paste 并进入插入模式防止多行粘贴缩进错乱">
                <CdsButton
                  size="xs"
                  variant={isViPasteOn ? 'primary' : 'secondary'}
                  disabled={!activeSession || undefined}
                  onClick={handleToggleViPaste}
                >
                  Vi 粘贴{isViPasteOn ? ': 开启' : '保护'}
                </CdsButton>
              </SimpleTooltip>
            </ReadonlyDisabled>
            <SimpleTooltip title="搜索当前终端输出">
              <CdsButton
                aria-label="搜索当前终端输出"
                size="xs"
                variant={searchBarOpen ? 'primary' : 'secondary'}
                icon={<Search size={14} aria-hidden="true" />}
                onClick={() => setSearchBarOpen((v) => !v)}
              />
            </SimpleTooltip>
            <SimpleTooltip title="清屏">
              <CdsButton
                aria-label="清屏"
                size="xs"
                variant="secondary"
                icon={<Eraser size={14} aria-hidden="true" />}
                disabled={!activeSession || undefined}
                onClick={() => {
                  if (activeSession) {
                    handlesRef.current.get(activeSession.tabId)?.clear()
                  }
                }}
              />
            </SimpleTooltip>
            <SimpleTooltip title="字号调整">
              <CdsButton
                aria-label="调整终端字号"
                size="xs"
                variant="secondary"
                icon={<Type size={14} aria-hidden="true" />}
                onClick={() => setFontSize((prev) => (prev >= 17 ? 12 : prev + 1))}
              >
                <Mono style={{ fontSize: 11 }}>{fontSize}px</Mono>
              </CdsButton>
            </SimpleTooltip>
            <SimpleTooltip title={isFullscreen ? '退出全屏' : '全屏工作台'}>
              <CdsButton
                aria-label={isFullscreen ? '退出全屏' : '进入全屏'}
                size="xs"
                variant="secondary"
                icon={isFullscreen ? <Minimize2 size={14} aria-hidden="true" /> : <Maximize2 size={14} aria-hidden="true" />}
                onClick={toggleFullscreen}
              />
            </SimpleTooltip>
            <CdsButton
              size="xs"
              variant={rightOpen ? 'primary' : 'secondary'}
              icon={<FolderOpen size={14} aria-hidden="true" />}
              onClick={() => setRightOpen((o) => !o)}
            >
              SFTP / 快捷命令
            </CdsButton>
          </div>
        </div>

        {/* 广播命令批量发送条 */}
        {broadcastEnabled && (
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              gap: 8,
              padding: '6px 10px',
              background: 'var(--cds-surface-3)',
              borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            }}
          >
            <Badge tone="warning">
              多机广播模式已启用 · 目标 <Mono>{broadcastTargets.length}</Mono> 台
            </Badge>
            <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
              <div style={{ flex: 1, minWidth: 0 }}>
                <Input
                  size="sm"
                  aria-label="批量命令"
                  placeholder="在此输入批量命令（回车同时发送至所有勾选的终端会话）…"
                  value={broadcastCmdInput}
                  onChange={(e) => setBroadcastCmdInput(e.target.value)}
                  onPressEnter={sendBroadcastInput}
                  style={{ fontFamily: "'JetBrains Mono Variable', monospace", fontSize: 12 }}
                />
              </div>
              <CdsButton size="xs" variant="primary" onClick={sendBroadcastInput}>
                广播执行
              </CdsButton>
            </ReadonlyDisabled>
          </div>
        )}

        {/* 终端输出关键字搜索条 */}
        {searchBarOpen && (
          <div
            style={{
              padding: '6px 10px',
              background: 'var(--cds-surface-2)',
              borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              <div style={{ width: 320 }}>
                <Input
                  allowClear
                  size="sm"
                  aria-label="检索当前终端缓冲区"
                  prefix={<Search size={14} aria-hidden="true" />}
                  placeholder="检索当前终端缓冲区关键字（如 error / OOM / Listening）…"
                  value={termSearchQuery}
                  onChange={(e) => handleTermSearchChange(e.target.value)}
                  onClear={() => handleTermSearchChange('')}
                />
              </div>
              <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
                匹配行：<Mono>{searchMatches.length}</Mono>
              </span>
            </div>
            {searchMatches.length > 0 && (
              <div
                style={{
                  marginTop: 6,
                  maxHeight: 110,
                  overflowY: 'auto',
                  padding: '4px 8px',
                  borderRadius: 6,
                  background: 'var(--cds-surface-0)',
                }}
              >
                {searchMatches.map((m) => (
                  <div key={m.lineNumber} style={{ fontSize: 11, lineHeight: 1.5 }}>
                    <Mono style={{ color: 'var(--cds-info)', marginRight: 8 }}>L{m.lineNumber}</Mono>
                    <Mono style={{ color: 'var(--cds-text-secondary)' }}>{m.text}</Mono>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}

        {/* 终端画布区（保持所有已打开会话常驻挂载，切换标签/分屏零重连） */}
        <div style={{ flex: 1, minHeight: 0, position: 'relative', background: '#0b0b0b' }}>
          {sessions.length === 0 ? (
            <div
              style={{
                height: '100%',
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                background: 'var(--cds-surface-1)',
              }}
            >
              <EmptyState
                title="WebSSH 终端就绪"
                hint="从左侧主机列表点击任意节点，或从「主机资产」列表点击「SSH 终端」，即可開啟支持多标签、分屏广播、高危命令拦截与 SFTP 文件管理的运维工作台。"
              />
            </div>
          ) : (
            <div
              style={{
                width: '100%',
                height: '100%',
                display: 'flex',
                flexDirection: splitMode === 'hsplit' ? 'column' : 'row',
              }}
            >
              {sessions.map((s) => {
                const isPrimary = s.tabId === activeSession?.tabId
                const isSecondary = splitMode !== 'single' && s.tabId === secondarySession?.tabId
                const isShown = isPrimary || isSecondary
                return (
                  <div
                    key={s.tabId}
                    onClick={() => {
                      if (!isPrimary) setActiveTabId(s.tabId)
                    }}
                    style={{
                      display: isShown ? 'flex' : 'none',
                      flex: 1,
                      minWidth: 0,
                      minHeight: 0,
                      borderRight:
                        splitMode === 'vsplit' && isPrimary && secondarySession
                          ? '1px solid var(--cds-border)'
                          : undefined,
                      borderBottom:
                        splitMode === 'hsplit' && isPrimary && secondarySession
                          ? '1px solid var(--cds-border)'
                          : undefined,
                    }}
                  >
                    <SingleSshPane
                      session={s}
                      fontSize={fontSize}
                      isBroadcastOn={broadcastEnabled}
                      onBroadcastInput={handleBroadcastFromPane}
                      onUpdateSession={updateSession}
                      registerHandle={registerHandle}
                    />
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </div>
    </div>
  )

  const rightDrawerContent = (
    <div style={{ display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0 }}>
      {rightTab === 'sftp' ? (
        <HostSftpPanel
          hostId={activeSession?.host.id}
          hostName={activeSession?.host.name}
          hostIp={activeSession?.host.ip}
          onInjectCommand={injectCommandToActiveOrBroadcast}
        />
      ) : (
        <QuickCommandsPanel
          commands={filteredQuickCmds}
          search={qcSearch}
          onSearchChange={setQcSearch}
          hasActiveSession={Boolean(activeSession)}
          broadcastEnabled={broadcastEnabled}
          onRun={injectCommandToActiveOrBroadcast}
          onEdit={(qc) => setQcDialog((d) => ({ open: true, editing: qc, seq: d.seq + 1 }))}
          onCreate={() => setQcDialog((d) => ({ open: true, editing: null, seq: d.seq + 1 }))}
          onChanged={() => qcQuery.retry()}
        />
      )}
    </div>
  )

  return (
    <div
      ref={workbenchRef}
      style={{
        position: isFullscreen ? 'fixed' : 'relative',
        inset: isFullscreen ? 0 : undefined,
        zIndex: isFullscreen ? 1000 : undefined,
        flex: isFullscreen ? undefined : 1,
        height: isFullscreen ? '100vh' : 'calc(100vh - 118px)',
        minHeight: 420,
        background: 'var(--cds-surface-2)',
        borderRadius: isFullscreen ? 0 : 'var(--radius-card)',
        boxShadow: 'var(--cds-panel-shadow)',
        overflow: 'hidden',
        display: 'flex',
        flexDirection: 'column',
      }}
    >
      <SplitWorkbench
        storageKey="kubea_host_terminal_split_ratio"
        defaultRightRatio={0.38}
        minLeftWidth={460}
        minRightWidth={320}
        fullHeight
        rightBodyPadding={0}
        rightOpen={rightOpen}
        onRightOpenChange={setRightOpen}
        rightTitle={
          <SegmentedControl<RightToolTab>
            size="sm"
            value={rightTab}
            onChange={(t) => setRightTab(t)}
            options={[
              { value: 'sftp', label: 'SFTP 文件管理', icon: <FolderOpen size={14} aria-hidden="true" /> },
              { value: 'quick_cmd', label: '快捷排障指令', icon: <Zap size={14} aria-hidden="true" /> },
            ]}
          />
        }
        rightExtra={
          activeSession ? (
            <Badge tone="success" icon={<Unplug size={12} aria-hidden="true" />}>
              <Mono>{activeSession.host.ip}</Mono>
            </Badge>
          ) : undefined
        }
        leftPane={leftCenterContent}
        rightPane={rightDrawerContent}
        style={{ flex: 1, minHeight: 0 }}
      />

      {/* 新增 / 编辑快捷排障指令弹窗 */}
      <QuickCommandDialog
        key={qcDialog.seq}
        open={qcDialog.open}
        editing={qcDialog.editing}
        onClose={() => setQcDialog((d) => ({ ...d, open: false }))}
        onSaved={() => qcQuery.retry()}
      />
    </div>
  )
}
