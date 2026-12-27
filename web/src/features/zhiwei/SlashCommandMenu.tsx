// 知微台会话能力斜杠命令菜单（SlashCommandMenu）· CDS 4.0
// 仅在用户草稿显式以单个 `/` 开头时激活；与 `!` 终端直连路径严格隔离，绝不从助手正文/工具输出/历史回放触发。
import { useEffect, useMemo, useRef, useState } from 'react'
import { AlertCircle, CheckCircle2, Play, RefreshCw, Slash, X } from 'lucide-react'
import {
  executeSessionCommand,
  getSessionCapabilities,
  parseLeadingSlashInput,
} from '../../api/aiPlugins.ts'
import type {
  AgentSessionCapabilitiesResponse,
  AgentSessionCommandResponse,
  AgentSlashCommandInfo,
} from '../../api/aiPlugins.ts'
import { isP3DrawerSlashCommand } from '../../api/aiSessionsP3.ts'
import { NEW_SESSION_ID } from '../../stores/useZhiweiStore.ts'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Spinner } from '../../components/ui'
import { CheckpointRestoreModal } from './CheckpointRestoreModal'
import { SessionTreeDrawer } from './SessionTreeDrawer'
import { SessionWatchBar } from './SessionWatchBar'
import { ZwBadge, ZwButton, ZwCard } from './ui/primitives'

export interface SlashCommandMenuProps {
  sessionId?: string
  value: string
  readOnly?: boolean
  onPickCommand?: (commandName: string, usage: string) => void
  onExecuted?: (command: string, result: AgentSessionCommandResponse) => void
  onClearDraft?: () => void
  onOpenTree?: () => void
  onOpenCheckpoints?: () => void
  onOpenWatch?: () => void
  loadCapabilitiesFn?: (sessionId: string) => Promise<AgentSessionCapabilitiesResponse>
  executeCommandFn?: typeof executeSessionCommand
  className?: string
}

function makeRequestId(): string {
  const rand = Math.random().toString(36).slice(2, 8)
  return `cmd-${Date.now()}-${rand}`
}

export function SlashCommandMenu({
  sessionId,
  value,
  readOnly = false,
  onPickCommand,
  onExecuted,
  onClearDraft,
  onOpenTree,
  onOpenCheckpoints,
  onOpenWatch,
  loadCapabilitiesFn = getSessionCapabilities,
  executeCommandFn = executeSessionCommand,
  className,
}: SlashCommandMenuProps) {
  const parsed = useMemo(() => (readOnly ? null : parseLeadingSlashInput(value)), [readOnly, value])
  const hasRealSession = Boolean(sessionId && sessionId !== NEW_SESSION_ID)

  const [capsBySession, setCapsBySession] = useState<Record<string, AgentSlashCommandInfo[]>>({})
  const [capsErrorBySession, setCapsErrorBySession] = useState<Record<string, string>>({})
  const [executingState, setExecutingState] = useState<{ sessionId: string; command: string } | null>(null)
  const [execErrorState, setExecErrorState] = useState<{ sessionId: string; message: string } | null>(null)
  const [lastResultState, setLastResultState] = useState<{
    sessionId: string
    command: string
    response: AgentSessionCommandResponse
  } | null>(null)
  const [p3Overlay, setP3Overlay] = useState<{ sessionId: string; kind: 'tree' | 'checkpoint' | 'watch' } | null>(null)

  const latestSessionIdRef = useRef(sessionId)
  useEffect(() => {
    latestSessionIdRef.current = sessionId
  }, [sessionId])

  const executingCmd = executingState && executingState.sessionId === sessionId ? executingState.command : null
  const execError = execErrorState && execErrorState.sessionId === sessionId ? execErrorState.message : null
  const lastResult = lastResultState && lastResultState.sessionId === sessionId ? lastResultState : null
  const activeOverlay = p3Overlay && p3Overlay.sessionId === sessionId ? p3Overlay.kind : null

  const loadedCaps = sessionId ? capsBySession[sessionId] : undefined
  const capsError = sessionId ? capsErrorBySession[sessionId] ?? null : null
  const loadingCaps = Boolean(parsed && hasRealSession && sessionId && !loadedCaps && !capsError)

  const retryLoadCaps = () => {
    if (!sessionId) return
    setCapsErrorBySession((prev) => {
      if (!prev[sessionId]) return prev
      const next = { ...prev }
      delete next[sessionId]
      return next
    })
  }

  useEffect(() => {
    if (!parsed || !hasRealSession || !sessionId) return
    if (capsBySession[sessionId] || capsErrorBySession[sessionId]) return
    let alive = true
    loadCapabilitiesFn(sessionId)
      .then((res) => {
        if (!alive) return
        setCapsBySession((prev) => ({
          ...prev,
          [sessionId]: Array.isArray(res?.slash_commands) ? res.slash_commands : [],
        }))
        setCapsErrorBySession((prev) => {
          if (!prev[sessionId]) return prev
          const next = { ...prev }
          delete next[sessionId]
          return next
        })
      })
      .catch((e: Error) => {
        if (!alive) return
        setCapsErrorBySession((prev) => ({
          ...prev,
          [sessionId]: e.message || '加载会话命令能力失败',
        }))
      })
    return () => {
      alive = false
    }
  }, [parsed, hasRealSession, sessionId, capsBySession, capsErrorBySession, loadCapabilitiesFn])

  const filteredCommands = useMemo(() => {
    if (!parsed || !sessionId) return []
    const all = capsBySession[sessionId] ?? []
    if (!parsed.query) return all
    return all.filter(
      (c) =>
        c.name.toLowerCase().includes(parsed.query) ||
        c.description.toLowerCase().includes(parsed.query),
    )
  }, [parsed, sessionId, capsBySession])

  const runCommand = async (cmd: AgentSlashCommandInfo) => {
    if (!sessionId || !hasRealSession || !cmd.available || executingCmd) return
    const reqSessionId = sessionId
    const cmdName = cmd.name.replace(/^\//, '')
    const p3Kind = isP3DrawerSlashCommand(cmdName)
    if (p3Kind) {
      onClearDraft?.()
      if (p3Kind === 'tree' && onOpenTree) {
        onOpenTree()
      } else if (p3Kind === 'checkpoint' && onOpenCheckpoints) {
        onOpenCheckpoints()
      } else if (p3Kind === 'watch' && onOpenWatch) {
        onOpenWatch()
      } else {
        setP3Overlay({ sessionId: reqSessionId, kind: p3Kind })
      }
      return
    }
    const args = parsed && parsed.command.toLowerCase() === cmdName.toLowerCase() ? parsed.args : ''
    setExecutingState({ sessionId: reqSessionId, command: cmdName })
    setExecErrorState(null)
    try {
      const response = await executeCommandFn(reqSessionId, {
        command: cmdName,
        ...(args ? { args } : {}),
        request_id: makeRequestId(),
      })
      if (latestSessionIdRef.current !== reqSessionId) return
      setLastResultState({ sessionId: reqSessionId, command: cmdName, response })
      onExecuted?.(cmdName, response)
      onClearDraft?.()
    } catch (e) {
      if (latestSessionIdRef.current !== reqSessionId) return
      setExecErrorState({ sessionId: reqSessionId, message: (e as Error).message || '命令执行失败' })
    } finally {
      setExecutingState((prev) =>
        prev && prev.sessionId === reqSessionId && prev.command === cmdName ? null : prev,
      )
    }
  }

  const showMenu = Boolean(parsed && hasRealSession)
  if (!showMenu && !lastResult && !execError && !activeOverlay) return null

  return (
    <div data-cds="SlashCommandMenu" className={className}>
      {showMenu && (
        <ZwCard className="px-3 py-2.5 flex flex-col gap-2">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 text-caption font-semibold text-ink-secondary">
              <Slash size={12} aria-hidden="true" className="text-[var(--cds-interact-text)]" />
              <span>会话扩展命令</span>
              {parsed?.command && (
                <span className="font-mono text-ink-muted">/{parsed.command}</span>
              )}
            </div>
            <span className="text-caption text-ink-muted">仅响应输入框首字符 /</span>
          </div>

          {loadingCaps ? (
            <div className="flex items-center gap-2 py-1.5 text-footnote text-ink-tertiary">
              <Spinner size={12} />
              <span>正在读取当前会话可用命令…</span>
            </div>
          ) : capsError ? (
            <div className="flex items-center justify-between gap-2 py-1 text-footnote text-[var(--cds-error)]">
              <span className="inline-flex items-center gap-1.5 min-w-0">
                <AlertCircle size={13} aria-hidden="true" className="shrink-0" />
                <span className="truncate">{capsError}</span>
              </span>
              <ZwButton size="xxs" variant="secondary" onClick={retryLoadCaps}>
                <RefreshCw size={11} aria-hidden="true" />
                重试
              </ZwButton>
            </div>
          ) : filteredCommands.length === 0 ? (
            <div className="py-1 text-footnote text-ink-tertiary">
              未匹配到服务端插件命令，可继续使用内置指令或技能
            </div>
          ) : (
            <div className="flex flex-col gap-1 max-h-44 overflow-y-auto" role="listbox" aria-label="会话扩展命令列表">
              {filteredCommands.map((cmd) => {
                const cleanName = cmd.name.replace(/^\//, '')
                const isRunning = executingCmd === cleanName
                return (
                  <div
                    key={cmd.name}
                    role="option"
                    aria-selected={false}
                    className="flex items-center justify-between gap-2 rounded-cds-sm bg-[var(--cds-surface-3)] px-2.5 py-1.5"
                  >
                    <button
                      type="button"
                      disabled={!cmd.available}
                      onClick={() => onPickCommand?.(cleanName, cmd.usage)}
                      className="min-w-0 flex-1 border-0 bg-transparent p-0 text-left cursor-pointer disabled:cursor-not-allowed disabled:opacity-55"
                    >
                      <div className="flex items-center gap-2 flex-wrap">
                        <span className="font-mono text-footnote font-semibold text-ink">
                          /{cleanName}
                        </span>
                        {cmd.usage && (
                          <span className="font-mono text-caption text-ink-muted truncate">
                            {cmd.usage}
                          </span>
                        )}
                        <ZwBadge tone={cmd.available ? 'interact' : 'neutral'}>
                          {cmd.available ? '可用' : '未启用'}
                        </ZwBadge>
                      </div>
                      {cmd.description && (
                        <div className="mt-0.5 text-caption text-ink-tertiary truncate">
                          {cmd.description}
                        </div>
                      )}
                    </button>
                    <ZwButton
                      size="xxs"
                      variant={cmd.available ? 'tinted' : 'secondary'}
                      disabled={!cmd.available || Boolean(executingCmd)}
                      loading={isRunning}
                      aria-label={`执行 /${cleanName}`}
                      onClick={() => void runCommand(cmd)}
                    >
                      <Play size={11} aria-hidden="true" />
                      {isRunning ? '执行中…' : '执行'}
                    </ZwButton>
                  </div>
                )
              })}
            </div>
          )}
        </ZwCard>
      )}

      {execError && (
        <div
          role="alert"
          className="mt-1.5 flex items-center justify-between gap-2 rounded-cds-sm bg-[var(--cds-tint-error)] px-3 py-1.5 text-footnote text-[var(--cds-error)]"
        >
          <span className="inline-flex items-center gap-1.5 min-w-0">
            <AlertCircle size={13} aria-hidden="true" className="shrink-0" />
            <span className="truncate">{execError}</span>
          </span>
          <button
            type="button"
            aria-label="关闭命令错误提示"
            onClick={() => setExecErrorState(null)}
            className="border-0 bg-transparent p-0.5 text-current cursor-pointer"
          >
            <X size={13} aria-hidden="true" />
          </button>
        </div>
      )}

      {lastResult && (
        <ZwCard
          data-cds="SlashCommandResult"
          className="mt-1.5 px-3 py-2 flex flex-col gap-1.5 border-l-[3px] border-l-[var(--cds-interact)]"
        >
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <CheckCircle2 size={13} aria-hidden="true" className="text-[var(--cds-success)] shrink-0" />
              <span className="font-mono text-caption font-semibold text-ink">
                /{lastResult.command}
              </span>
              <span className="text-footnote text-ink-secondary truncate">
                {lastResult.response.summary}
              </span>
            </div>
            <button
              type="button"
              aria-label="关闭命令结果"
              onClick={() => setLastResultState(null)}
              className="border-0 bg-transparent p-0.5 text-ink-tertiary hover:text-ink cursor-pointer"
            >
              <X size={13} aria-hidden="true" />
            </button>
          </div>
          {lastResult.response.data != null && (
            <pre className="m-0 max-h-36 overflow-auto rounded-cds-sm bg-[var(--cds-surface-0)] px-2.5 py-1.5 font-mono text-caption text-ink-secondary">
              {typeof lastResult.response.data === 'string'
                ? lastResult.response.data
                : JSON.stringify(lastResult.response.data, null, 2)}
            </pre>
          )}
        </ZwCard>
      )}

      {sessionId && hasRealSession && activeOverlay === 'tree' && (
        <SessionTreeDrawer
          key={`slash-tree:${sessionId}`}
          open
          onOpenChange={(next) => { if (!next) setP3Overlay(null) }}
          sessionId={sessionId}
          readOnly={readOnly}
        />
      )}
      {sessionId && hasRealSession && activeOverlay === 'checkpoint' && (
        <CheckpointRestoreModal
          key={`slash-cp:${sessionId}`}
          open
          onOpenChange={(next) => { if (!next) setP3Overlay(null) }}
          sessionId={sessionId}
          readOnly={readOnly}
        />
      )}
      {sessionId && hasRealSession && activeOverlay === 'watch' && (
        <Sheet open onOpenChange={(next) => { if (!next) setP3Overlay(null) }}>
          <SheetContent side="right" width={500} aria-label="有界盯盘">
            <SheetHeader>
              <SheetTitle>会话有界盯盘</SheetTitle>
            </SheetHeader>
            <SheetBody>
              <SessionWatchBar
                key={`slash-watch:${sessionId}`}
                sessionId={sessionId}
                readOnly={readOnly}
              />
            </SheetBody>
          </SheetContent>
        </Sheet>
      )}
    </div>
  )
}
