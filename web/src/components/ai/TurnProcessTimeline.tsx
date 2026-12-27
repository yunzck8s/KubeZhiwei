// 3.2 顶部同位实时过程时间轴 (TurnProcessTimeline) · Open Claude UI (CDS 2.0)
// 始终锚定在助手消息顶部同一槽位：
// - 流式期间 (streaming=true)：展示三点波浪指示器 + 当前步骤 + 实时秒表；
// - 流式结束 (streaming=false)：原地平滑收口为汇总统计行，无 DOM 插入导致的整屏文字跳动；
// - 内部 ToolCard 行展开与「预览」按钮点击完全解耦，SubagentCard 支持窄屏折行。
import { useState } from 'react'
import { Check, ChevronDown, ExternalLink, GitBranch } from 'lucide-react'
import type { ChatUsage } from '../../api/ai'
import type { SubagentLiveItem } from '../../stores/useZhiweiStore'
import { useZhiweiClock } from '../../lib/zhiweiClock'
import { normalizeWorkspacePath } from '../../lib/aiInspectorModel'
import {
  getPendingConfirmStatusCopy,
  resolveExitPlanMarkdown,
  resolveQuestionReceipt,
} from '../../lib/askUserQuestionModel'
import { describeTool, resultBadge } from '../../lib/toolLabel'
import { summarizeActivityTools } from '../../lib/turnActivityModel'
import type { ActivityStepItem } from '../../lib/turnActivityModel'
import { shortJson } from '../../lib/format'
import { Markdown } from '../Markdown'
import { QuietDotsWave, Spinner, StatusDot } from '../ui'
import { RollingNumber, ShimmerText } from './AiMotionPrimitives'
import { SubagentTraceWaterfall } from './SubagentTraceWaterfall'
import { ThinkingAccordion } from './ThinkingAccordion'

const MONO = 'var(--cds-font-mono)' // taste-skill-ignore: tool identifier and JSON trace
const SUBAGENT_TOOLS = ['Task', 'Agent']
const ARTIFACT_TOOLS = ['Write', 'Edit', 'MultiEdit', 'NotebookEdit']

const toolShortName = (name: string) => name.replace(/^mcp__(kubea|kubernetes|k8s|vm)__/, '')

function artifactPathOf(name: string, input: unknown): string {
  if (!ARTIFACT_TOOLS.includes(toolShortName(name))) return ''
  const inp = input as { file_path?: string; notebook_path?: string } | null | undefined
  return normalizeWorkspacePath(inp?.file_path ?? inp?.notebook_path ?? '')
}

export interface TimelineToolItem {
  id: string
  name: string
  input: unknown
  status: 'running' | 'done' | 'error' | 'denied'
  preview?: string
  truncated?: boolean
  fullLen?: number
  deniedReason?: string
  parentId?: string | null
  subagentType?: string
  description?: string
  childText?: string
  startedAt?: number
  endedAt?: number
  durationMs?: number
  hostExecTier0AutoApproved?: boolean
}

function fmtElapsed(sec: number): string {
  if (sec < 60) return `${sec}s`
  return `${Math.floor(sec / 60)}m${sec % 60}s`
}

function fmtTokens(u: ChatUsage): string {
  const n =
    (u.input_tokens ?? 0) +
    (u.cache_read_input_tokens ?? 0) +
    (u.cache_creation_input_tokens ?? 0) +
    (u.output_tokens ?? 0)
  if (!n) return ''
  return n < 1000 ? `${n} tok` : `${(n / 1000).toFixed(1)}k tok`
}

function Elapsed({ since }: { since?: number }) {
  const nowMs = useZhiweiClock(true, 1000)
  const sec = since ? Math.max(0, Math.floor((nowMs - since) / 1000)) : 0
  return <span className="tabular-nums">{fmtElapsed(sec)}</span>
}

export function ToolCard({
  tool,
  onOpenArtifact,
}: {
  tool: TimelineToolItem
  onOpenArtifact?: (path: string) => void
}) {
  const [open, setOpen] = useState(false)
  const [hover, setHover] = useState(false)
  const short = toolShortName(tool.name)
  const filePath = artifactPathOf(tool.name, tool.input)
  const label = describeTool(tool.name, tool.input)
  const badge = resultBadge(tool.preview)
  const questionReceipt = short === 'AskUserQuestion' ? resolveQuestionReceipt(tool.input, tool.preview) : ''
  const planMd = short === 'ExitPlanMode' ? resolveExitPlanMarkdown(tool.input, tool.preview) : ''

  const statusDotProps =
    tool.status === 'error'
      ? { kind: 'error' as const }
      : tool.status === 'denied'
        ? { color: 'var(--cds-text-tertiary)' }
        : { kind: 'ready' as const }

  return (
    <div style={{ margin: '1px 0' }}>
      <div
        role="button"
        tabIndex={0}
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault()
            setOpen((v) => !v)
          }
        }}
        onMouseEnter={() => setHover(true)}
        onMouseLeave={() => setHover(false)}
        style={{
          display: 'flex',
          alignItems: 'center',
          gap: 8,
          padding: '5px 8px',
          borderRadius: 6,
          cursor: 'pointer',
          background: hover || open ? 'var(--cds-fill-ghost-hover)' : 'transparent',
          transition: 'background var(--cds-dur-snap) var(--cds-ease-swift)',
        }}
      >
        {tool.status === 'running' ? <Spinner size={12} /> : <StatusDot {...statusDotProps} />}
        <span
          style={{
            flex: 1,
            minWidth: 0,
            fontFamily: label.known ? undefined : MONO,
            fontSize: 13,
            fontWeight: 'var(--cds-wght-medium, 500)',
            color: 'var(--cds-text-primary)',
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
          }}
        >
          {label.text}
        </span>
        {questionReceipt && (
          <span
            title={questionReceipt}
            style={{
              flex: '0 1 auto',
              maxWidth: 240,
              fontSize: 12,
              color: 'var(--cds-text-secondary)',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            {questionReceipt}
          </span>
        )}
        {short === 'host_exec' &&
          tool.hostExecTier0AutoApproved &&
          tool.status !== 'denied' &&
          tool.status !== 'error' && (
            <span
              style={{
                flex: 'none',
                fontSize: 11,
                fontWeight: 500,
                padding: '1px 6px',
                borderRadius: 4,
                background: 'var(--cds-tint-success)',
                color: 'var(--cds-success)',
              }}
            >
              Tier 0 只读 · 自动放行
            </span>
          )}
        {badge && <span style={{ flex: 'none', fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{badge}</span>}
        {filePath && onOpenArtifact && (
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation()
              onOpenArtifact(filePath)
            }}
            style={{
              flex: 'none',
              border: 'none',
              background: 'var(--cds-surface-3)',
              color: 'var(--cds-text-secondary)',
              fontSize: 12,
              fontWeight: 500,
              fontFamily: 'inherit',
              padding: '2px 7px',
              borderRadius: 5,
              cursor: 'pointer',
              display: 'inline-flex',
              alignItems: 'center',
              gap: 4,
            }}
          >
            <span>预览</span>
            <ExternalLink size={11} />
          </button>
        )}
        {tool.status === 'error' && (
          <span
            style={{
              fontSize: 11,
              fontWeight: 600,
              padding: '1px 6px',
              borderRadius: 4,
              background: 'var(--cds-tint-error)',
              color: 'var(--cds-error)',
              flex: 'none',
            }}
          >
            失败
          </span>
        )}
        {tool.status === 'denied' && (
          <span
            title={tool.deniedReason}
            style={{
              fontSize: 11,
              fontWeight: 500,
              padding: '1px 6px',
              borderRadius: 4,
              background: 'var(--cds-surface-3)',
              color: 'var(--cds-text-tertiary)',
              flex: 'none',
            }}
          >
            已拒绝
          </span>
        )}
        <ChevronDown
          size={11}
          style={{
            color: 'var(--cds-text-tertiary)',
            transition: 'transform var(--cds-dur-snap) var(--cds-ease-swift)',
            transform: open ? 'rotate(180deg)' : undefined,
            flex: 'none',
          }}
        />
      </div>

      {/* CSS Grid 0fr <-> 1fr 平滑折叠区 */}
      <div className="cds-grid-collapse" data-open={open ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          <div
            style={{
              margin: '2px 0 6px 8px',
              paddingLeft: 12,
              borderLeft: '2px solid var(--cds-border)',
            }}
          >
            <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 4 }}>
              <span style={{ fontFamily: MONO, color: 'var(--cds-text-secondary)' }}>{short}</span>
              <span style={{ marginLeft: 8 }}>{planMd ? '方案内容' : '调用参数'}</span>
            </div>
            {questionReceipt && (
              <div style={{ fontSize: 12, color: 'var(--cds-text-primary)', marginBottom: 8 }}>
                {questionReceipt}
              </div>
            )}
            {planMd ? (
              <div
                style={{
                  padding: '10px 12px',
                  borderRadius: 8,
                  background: 'var(--cds-surface-1)',
                  boxShadow: 'var(--cds-sandbox-shadow)',
                  maxHeight: 320,
                  overflowY: 'auto',
                }}
              >
                <Markdown text={planMd} embeddedSurface />
              </div>
            ) : (
              <pre
                style={{
                  margin: 0,
                  fontFamily: MONO,
                  fontSize: 12,
                  color: 'var(--cds-text-secondary)',
                  whiteSpace: 'pre-wrap',
                  wordBreak: 'break-all',
                }}
              >
                {shortJson(tool.input, 2000)}
              </pre>
            )}
            {tool.status === 'denied' && (
              <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginTop: 8 }}>
                该调用被自动拒绝{tool.deniedReason ? `：${tool.deniedReason}` : ''}
              </div>
            )}
            {tool.preview && (
              <>
                <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', margin: '8px 0 4px' }}>
                  结果摘要
                  {tool.truncated && (
                    <span className="tabular-nums" style={{ marginLeft: 6, fontWeight: 600, color: 'var(--cds-warning)' }}>
                      已截断{tool.fullLen ? `（原始 ${tool.fullLen} 字符）` : ''}
                    </span>
                  )}
                </div>
                <pre
                  style={{
                    margin: 0,
                    fontFamily: MONO,
                    fontSize: 12,
                    color: tool.status === 'error' ? 'var(--cds-error)' : 'var(--cds-text-secondary)',
                    whiteSpace: 'pre-wrap',
                    wordBreak: 'break-all',
                    maxHeight: 220,
                    overflowY: 'auto',
                  }}
                >
                  {tool.preview}
                </pre>
              </>
            )}
          </div>
        </div>
      </div>
    </div>
  )
}

export function SubagentCard({
  tool,
  children,
  onOpenArtifact,
}: {
  tool: TimelineToolItem
  children: TimelineToolItem[]
  onOpenArtifact?: (path: string) => void
}) {
  const [manual, setManual] = useState<boolean | null>(null)
  const running = tool.status === 'running'
  const open = manual ?? running
  const st = running
    ? { kind: 'running' as const, bg: 'var(--cds-tint-warning)', color: 'var(--cds-warning)', label: '执行中' }
    : tool.status === 'error'
      ? { kind: 'error' as const, bg: 'var(--cds-tint-error)', color: 'var(--cds-error)', label: '失败' }
      : { kind: 'ready' as const, bg: 'var(--cds-tint-success)', color: 'var(--cds-success)', label: '完成' }
  const doneCount = children.filter((t) => t.status !== 'running').length

  return (
    <div
      style={{
        margin: '6px 0',
        borderLeft: '2px solid var(--cds-border-strong)',
        borderRadius: '0 8px 8px 0',
        background: 'var(--cds-alpha-1)',
        overflow: 'hidden',
      }}
    >
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setManual(!open)}
        style={{
          width: '100%',
          border: 'none',
          background: 'transparent',
          fontFamily: 'inherit',
          textAlign: 'left',
          display: 'flex',
          alignItems: 'center',
          flexWrap: 'wrap',
          gap: '4px 8px',
          padding: '7px 10px',
          cursor: 'pointer',
        }}
      >
        {running ? <Spinner size={12} /> : <StatusDot kind={st.kind} />}
        <span style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-primary)', flex: 'none' }}>子代理</span>
        {tool.subagentType && (
          <span
            style={{
              fontFamily: MONO,
              fontSize: 11,
              fontWeight: 500,
              padding: '1px 6px',
              borderRadius: 4,
              background: 'var(--cds-surface-3)',
              color: 'var(--cds-text-secondary)',
              flex: 'none',
            }}
          >
            {tool.subagentType}
          </span>
        )}
        <span
          style={{
            flex: 1,
            minWidth: 140,
            fontSize: 13,
            color: 'var(--cds-text-secondary)',
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
          }}
        >
          {tool.description || shortJson(tool.input, 80)}
        </span>
        {children.length > 0 && (
          <span className="tabular-nums" style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', flex: 'none' }}>
            {doneCount}/{children.length} 工具
          </span>
        )}
        <span
          style={{
            fontSize: 11,
            fontWeight: 600,
            padding: '1px 6px',
            borderRadius: 4,
            background: st.bg,
            color: st.color,
            flex: 'none',
          }}
        >
          {st.label}
        </span>
        <ChevronDown
          size={11}
          style={{
            color: 'var(--cds-text-tertiary)',
            transition: 'transform var(--cds-dur-snap) var(--cds-ease-swift)',
            transform: open ? 'rotate(180deg)' : undefined,
            flex: 'none',
          }}
        />
      </button>

      <div className="cds-grid-collapse" data-open={open ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          <div style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)', padding: '4px 12px 6px' }}>
            {children.map((t) => (
              <ToolCard key={t.id} tool={t} onOpenArtifact={onOpenArtifact} />
            ))}
            {tool.childText && (
              <div
                style={{
                  fontSize: 13,
                  color: 'var(--cds-text-secondary)',
                  lineHeight: 1.65,
                  whiteSpace: 'pre-wrap',
                  wordBreak: 'break-word',
                  margin: '6px 0',
                }}
              >
                {tool.childText}
              </div>
            )}
            {children.length === 0 && !tool.childText && running && (
              <div style={{ fontSize: 13, color: 'var(--cds-text-tertiary)', padding: '6px 0' }}>子代理运行中…</div>
            )}
            {tool.preview && (
              <>
                <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', margin: '8px 0 4px' }}>结果摘要</div>
                <pre
                  style={{
                    margin: 0,
                    fontFamily: MONO,
                    fontSize: 12,
                    color: tool.status === 'error' ? 'var(--cds-error)' : 'var(--cds-text-secondary)',
                    whiteSpace: 'pre-wrap',
                    wordBreak: 'break-all',
                    maxHeight: 220,
                    overflowY: 'auto',
                  }}
                >
                  {tool.preview}
                </pre>
              </>
            )}
          </div>
        </div>
      </div>
    </div>
  )
}

export interface TimelineConfirmBrief {
  tool_use_id: string
  name: string
  input: unknown
  status: 'pending' | 'running' | 'done' | 'error' | 'denied' | 'timeout'
  startedAt?: number
  execStartedAt?: number
}

export function TurnProcessTimeline({
  tools,
  confirms = [],
  streaming,
  steps,
  hasLiveThinking = false,
  liveThinkingSince,
  durationMs,
  usage,
  costUSD,
  subagents,
  onOpenArtifact,
}: {
  tools: TimelineToolItem[]
  confirms?: TimelineConfirmBrief[]
  streaming: boolean
  steps?: ActivityStepItem[]
  hasLiveThinking?: boolean
  liveThinkingSince?: number
  thinkingDurationMs?: number
  durationMs?: number
  usage?: ChatUsage
  costUSD?: number
  subagents?: Readonly<Record<string, SubagentLiveItem>>
  onOpenArtifact?: (path: string) => void
}) {
  const [manual, setManual] = useState<boolean | null>(null)
  const [showWaterfall, setShowWaterfall] = useState(false)

  if (tools.length === 0 && confirms.length === 0) return null

  const ids = new Set(tools.map((t) => t.id))
  const toolById = new Map(tools.map((t) => [t.id, t]))
  const childMap = new Map<string, TimelineToolItem[]>()
  for (const t of tools) {
    if (t.parentId && ids.has(t.parentId)) {
      const arr = childMap.get(t.parentId) ?? []
      arr.push(t)
      childMap.set(t.parentId, arr)
    }
  }
  const topTools = tools.filter((t) => !t.parentId || !ids.has(t.parentId))

  const runningTool = tools.findLast((t) => t.status === 'running')
  const runningConfirm = confirms.findLast((c) => c.status === 'running')
  const pendingConfirm = confirms.find((c) => c.status === 'pending')
  const hasActiveCall = Boolean(runningTool || runningConfirm || pendingConfirm)
  let liveKey = 'tools-active'
  let liveTitle = '正在执行工具调用…'
  let liveSince: number | undefined

  if (runningTool) {
    const label = describeTool(runningTool.name, runningTool.input).text
    const parent = runningTool.parentId ? tools.find((t) => t.id === runningTool.parentId) : undefined
    if (parent) {
      const task = parent.description || describeTool(parent.name, parent.input).text
      liveKey = `sub:${runningTool.id}`
      liveTitle = `子代理 · ${task} · ${label}`
    } else {
      liveKey = `tool:${runningTool.id}`
      liveTitle = label
    }
    liveSince = runningTool.startedAt
  } else if (runningConfirm) {
    liveKey = `cf-run:${runningConfirm.tool_use_id}`
    liveTitle = describeTool(runningConfirm.name, runningConfirm.input).text
    liveSince = runningConfirm.execStartedAt ?? runningConfirm.startedAt
  } else if (pendingConfirm) {
    liveKey = `cf-wait:${pendingConfirm.tool_use_id}`
    const copy = getPendingConfirmStatusCopy(pendingConfirm.name)
    liveTitle = `${copy.timelinePrefix} · ${describeTool(pendingConfirm.name, pendingConfirm.input).text}`
    liveSince = pendingConfirm.startedAt
  }

  const isGroupActive = Boolean(streaming && (hasActiveCall || hasLiveThinking))
  const summary = summarizeActivityTools(topTools, confirms, isGroupActive)

  const stats = !streaming
    ? [
        durationMs ? `${Math.max(1, Math.round(durationMs / 1000))}s` : '',
        usage ? fmtTokens(usage) : '',
        costUSD ? `$${costUSD.toFixed(4)}` : '',
      ].filter(Boolean)
    : []

  const hasThinkingSteps = Boolean(steps?.some((s) => s.kind === 'thinking' && s.text?.trim()))
  const canExpand = tools.length > 0 || hasThinkingSteps
  const open = manual ?? false

  const renderTopTool = (t: TimelineToolItem) => {
    const isSub = SUBAGENT_TOOLS.includes(toolShortName(t.name)) && (t.subagentType || childMap.has(t.id))
    return isSub ? (
      <SubagentCard
        key={t.id}
        tool={t}
        children={childMap.get(t.id) ?? []}
        onOpenArtifact={onOpenArtifact}
      />
    ) : (
      <ToolCard key={t.id} tool={t} onOpenArtifact={onOpenArtifact} />
    )
  }

  return (
    <div data-cds="TurnProcessTimeline" style={{ margin: '2px 0 8px' }}>
      <button
        type="button"
        disabled={!canExpand}
        aria-expanded={canExpand ? open : undefined}
        onClick={canExpand ? () => setManual(!open) : undefined}
        style={{
          border: 'none',
          fontFamily: 'inherit',
          textAlign: 'left',
          display: 'inline-flex',
          alignItems: 'center',
          gap: 6,
          padding: '4px 8px 4px 6px',
          borderRadius: 7,
          cursor: canExpand ? 'pointer' : 'default',
          userSelect: 'none',
          background: open ? 'var(--cds-alpha-1)' : 'transparent',
          transition: 'background-color var(--cds-dur-snap) ease',
          whiteSpace: 'nowrap',
          maxWidth: '100%',
          overflow: 'hidden',
        }}
      >
        <span style={{ display: 'inline-flex', alignItems: 'center', flexShrink: 0 }}>
          {isGroupActive ? (
            <QuietDotsWave />
          ) : summary.errorCount > 0 ? (
            <StatusDot kind="error" />
          ) : (
            <Check size={12} style={{ color: 'var(--cds-success)' }} />
          )}
        </span>

        <span
          className="tabular-nums"
          style={{
            fontSize: 13,
            fontWeight: 'var(--cds-wght-medium, 500)',
            color: summary.errorCount > 0 && !isGroupActive ? 'var(--cds-error)' : 'var(--cds-text-secondary)',
            display: 'inline-flex',
            alignItems: 'center',
            gap: 4,
            flexShrink: 0,
          }}
        >
          <span>{summary.headlinePrefix}</span>
          <RollingNumber value={summary.totalCalls} />
          <span>次工具</span>
        </span>

        {summary.detailText && (
          <span
            title={summary.detailText}
            style={{
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              minWidth: 0,
              flex: isGroupActive ? '0 0 auto' : '0 1 auto',
            }}
          >
            · {summary.detailText}
          </span>
        )}

        {summary.errorCount > 0 && (
          <span
            className="tabular-nums"
            style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-error)', flexShrink: 0 }}
          >
            · {summary.errorCount} 失败
          </span>
        )}

        {summary.deniedCount > 0 && (
          <span
            className="tabular-nums"
            style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}
          >
            · {summary.deniedCount} 已拒绝
          </span>
        )}

        {isGroupActive && hasActiveCall && (
          <span
            key={liveKey}
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 5,
              minWidth: 0,
              flex: '0 1 auto',
              overflow: 'hidden',
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
            }}
          >
            <span style={{ flexShrink: 0 }}>·</span>
            <ShimmerText
              active
              style={{
                display: 'inline-block',
                maxWidth: '100%',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
                minWidth: 0,
              }}
            >
              {liveTitle}
            </ShimmerText>
            <span style={{ flexShrink: 0 }}>
              <Elapsed key={liveKey} since={liveSince} />
            </span>
          </span>
        )}

        {isGroupActive && !hasActiveCall && hasLiveThinking && (
          <span
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 5,
              minWidth: 0,
              flex: '0 1 auto',
              overflow: 'hidden',
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
            }}
          >
            <span style={{ flexShrink: 0 }}>·</span>
            <ShimmerText
              active
              style={{
                display: 'inline-block',
                maxWidth: '100%',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
                minWidth: 0,
              }}
            >
              深度分析结果中…
            </ShimmerText>
            <span style={{ flexShrink: 0 }}>
              <Elapsed key="live-think" since={liveThinkingSince} />
            </span>
          </span>
        )}

        {stats.length > 0 && (
          <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}>
            · {stats.join(' · ')}
          </span>
        )}

        {canExpand && (
          <ChevronDown
            size={11}
            style={{
              color: 'var(--cds-text-tertiary)',
              transition: 'transform var(--cds-dur-snap) var(--cds-ease-swift)',
              transform: open ? 'rotate(180deg)' : undefined,
              flexShrink: 0,
            }}
          />
        )}
      </button>

      {/* 工具与中间思考时序展开抽屉 */}
      <div className="cds-grid-collapse" data-open={open && canExpand ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          <div
            style={{
              marginTop: 4,
              marginBottom: 4,
              paddingLeft: 10,
              borderLeft: '2px solid var(--cds-border)',
            }}
          >
            <div style={{ display: 'flex', justifyContent: 'flex-end', marginBottom: 4 }}>
              <button
                type="button"
                aria-pressed={showWaterfall}
                onClick={() => setShowWaterfall((v) => !v)}
                className="inline-flex items-center gap-1 rounded-[6px] border-0 bg-[var(--cds-surface-3)] px-2 py-0.5 text-[11px] font-medium text-[var(--cds-text-secondary)] hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)] cursor-pointer"
              >
                <GitBranch size={11} aria-hidden="true" />
                <span>{showWaterfall ? '返回明细' : '并发瀑布'}</span>
              </button>
            </div>
            {showWaterfall ? (
              <SubagentTraceWaterfall
                tools={tools}
                subagents={subagents}
                defaultView="waterfall"
              />
            ) : steps && steps.length > 0
              ? steps.map((step) => {
                  if (step.kind === 'thinking') {
                    if (!step.text?.trim()) return null
                    return (
                      <ThinkingAccordion
                        key={step.id}
                        compact
                        text={step.text}
                        isThinkingLive={Boolean(streaming && step.live)}
                        turnStreaming={streaming}
                        showCompactPreview={false}
                        thinkingSince={step.thinkingSince}
                        thinkingDurationMs={step.durationMs}
                      />
                    )
                  }
                  const stepTools = (step.toolIds ?? [])
                    .map((id) => toolById.get(id))
                    .filter((t): t is TimelineToolItem => Boolean(t && (!t.parentId || !ids.has(t.parentId))))
                  return stepTools.map(renderTopTool)
                })
              : topTools.map(renderTopTool)}
          </div>
        </div>
      </div>
    </div>
  )
}
