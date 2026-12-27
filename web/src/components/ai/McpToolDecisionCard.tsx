// 消息流内联待决审批与交互决策卡片 (McpToolDecisionCard) - Open Claude UI (CDS 2.0)
// 仅在 pending 阶段驻留 TurnProcessTimeline 盒外；决策完成后立即并入上方时间线由 ToolCard 渲染终态回执：
// - AskUserQuestion：渲染 <AskUserQuestionForm /> 供单选/多选/自定义作答或跳过提问；
// - ExitPlanMode：在 Surface 1 内凹容器中以 <Markdown /> 渲染方案正文供审阅批准或继续调研；
// - 其余写工具：展示目标资源摘要、入参预览与 拒绝(D) / 本会话放行(S) / 单次批准(A) 三阶按钮。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { BorderBeam } from 'border-beam'
import { Check, ChevronDown, ChevronUp, X } from 'lucide-react'
import { useReducedMotion } from 'motion/react'
import { confirmTool, isTurnMismatchError, previewK8sTool, type K8sToolPreviewResponse } from '../../api/ai'
import { useOptionalApp } from '../../context/AppContext'
import {
  buildAskUserAnswers,
  createInitialQuestionDrafts,
  extractExitPlanMarkdown,
  isAskUserSubmittable,
  parseAskUserQuestions,
  type QuestionDraft,
} from '../../lib/askUserQuestionModel'
import {
  evaluateClientDecisionRisk,
  extractHostExecCardMeta,
  isSingleApprovalOnlyTool,
  resolveDecisionReadonlyPerm,
  type ShellInspectionPayload,
} from '../../lib/toolDecisionPolicy'
import { describeTool, resultBadge } from '../../lib/toolLabel'
import { useZhiweiClock } from '../../lib/zhiweiClock'
import { Markdown } from '../Markdown'
import { CdsButton, PulseRunningDot, ReadonlyDisabled, Spinner, StatusDot } from '../ui'
import { Badge } from '../ui/badge'
import { useMessage } from '../ui/use-message'
import { AgentGate } from '../motion/AgentGate'
import { McpPendingInteraction } from './McpDecisionActionBar'
import { ToolPreviewBanner } from './ToolPreviewBanner'

const MONO = 'var(--cds-font-mono)' // taste-skill-ignore: JSON payload and tool identifier
const DEFAULT_CONFIRM_TIMEOUT_MS = 1_800_000
const toolShortName = (name: string) => name.replace(/^mcp__(kubea|kubernetes|k8s|vm)__/, '')

const PENDING_BADGE_BY_TOOL: Record<string, { bg: string; color: string; text: string; leftBar: string }> = {
  AskUserQuestion: {
    bg: 'var(--cds-tint-brand)',
    color: 'var(--cds-clay)',
    text: '需要你的选择',
    leftBar: '3px solid var(--cds-clay)',
  },
  ExitPlanMode: {
    bg: 'var(--cds-tint-warning)',
    color: 'var(--cds-warning)',
    text: '方案待确认',
    leftBar: '3px solid var(--cds-warning)',
  },
}

const DEFAULT_PENDING_BADGE = {
  bg: 'var(--cds-tint-warning)',
  color: 'var(--cds-warning)',
  text: '等待授权',
  leftBar: '3px solid var(--cds-warning)',
}

export interface McpToolDecisionItem {
  tool_use_id: string
  turnId?: string
  name: string
  input: unknown
  status: 'pending' | 'running' | 'done' | 'error' | 'denied' | 'timeout'
  decision?: 'allow' | 'allow_always' | 'deny' | 'timeout'
  /** 确认请求发起时刻（毫秒），用于跨页重连保持真实倒计时 */
  startedAt?: number
  /** 超时预算（毫秒，默认 30 分钟 = 1800000） */
  timeoutMs?: number
  /** 批准后开始执行时刻（毫秒） */
  execStartedAt?: number
  /** 执行耗时（毫秒） */
  durationMs?: number
  /** 执行输出摘要或拒绝/超时说明 */
  preview?: string
  truncated?: boolean
  fullLen?: number
  reason?: string
  singleApprovalOnly?: boolean
  riskWarning?: string
  shellInspection?: ShellInspectionPayload | Record<string, unknown>
  grayzoneReason?: string
}

function extractTargetCluster(input: unknown): string {
  if (!input || typeof input !== 'object' || Array.isArray(input)) return ''
  const val = (input as Record<string, unknown>).cluster
  return typeof val === 'string' ? val.trim() : ''
}

function formatCountdown(sec: number): string {
  const m = Math.floor(sec / 60)
  const s = sec % 60
  return `${m}:${String(s).padStart(2, '0')}` // taste-skill-ignore: clock countdown
}

function formatDurationMs(ms?: number): string {
  if (!ms || ms <= 0) return ''
  if (ms < 1000) return `${ms}ms`
  return `${(ms / 1000).toFixed(1)}s`
}

function formatPrettyInput(input: unknown, cap = 4000): string {
  if (input == null) return '{}'
  if (typeof input === 'string') {
    return input.length > cap ? `${input.slice(0, cap)}\n...` : input
  }
  try {
    const raw = JSON.stringify(input, null, 2) ?? '{}'
    return raw.length > cap ? `${raw.slice(0, cap)}\n...` : raw
  } catch {
    const fallback = String(input)
    return fallback.length > cap ? `${fallback.slice(0, cap)}\n...` : fallback
  }
}

function extractTargetMeta(input: unknown): Array<{ key: string; value: string }> {
  if (!input || typeof input !== 'object' || Array.isArray(input)) return []
  const rec = input as Record<string, unknown>
  const out: Array<{ key: string; value: string }> = []
  const pick = (field: string, label: string) => {
    const val = rec[field]
    if (typeof val === 'string' && val.trim()) {
      out.push({ key: label, value: val.trim() })
    } else if (typeof val === 'number' && Number.isFinite(val)) {
      out.push({ key: label, value: String(val) })
    }
  }
  pick('cluster', '集群')
  pick('namespace', '命名空间')
  if (rec.pod) pick('pod', 'Pod')
  else if (rec.deployment) pick('deployment', 'Deployment')
  else if (rec.statefulset) pick('statefulset', 'StatefulSet')
  else if (rec.daemonset) pick('daemonset', 'DaemonSet')
  else if (rec.service) pick('service', 'Service')
  else if (rec.node) pick('node', '节点')
  else if (rec.name) pick('name', '目标')
  pick('replicas', '副本数')
  pick('title', '标题')
  pick('mode', '模式')
  pick('filename', '文件名')
  if (Array.isArray(rec.targets) && rec.targets.length > 0) {
    out.push({ key: '目标群', value: rec.targets.join(', ') })
  }
  if (out.length < 4 && typeof rec.file_path === 'string' && rec.file_path.trim()) {
    out.push({ key: '文件', value: rec.file_path.trim() })
  }
  return out.slice(0, 4)
}

export function McpToolDecisionCard({
  item,
  sessionId,
  turnId,
  onStale,
  onDecided,
  hotkeyEnabled = true,
  readOnly = false,
}: {
  item: McpToolDecisionItem
  sessionId: string
  turnId?: string
  onStale: (id: string, turnId?: string) => void
  onDecided?: (
    id: string,
    decision: 'allow' | 'allow_always' | 'deny',
    reason?: string,
    answers?: Record<string, string>,
    turnId?: string,
  ) => void
  /** 当同一回合存在多张待确认卡片时，仅首张 pending 卡片响应全局 A/S/D 快捷键 */
  hotkeyEnabled?: boolean
  readOnly?: boolean
}) {
  const message = useMessage()
  const app = useOptionalApp()
  const reduced = useReducedMotion()
  const timeoutMs = item.timeoutMs && item.timeoutMs > 0 ? item.timeoutMs : DEFAULT_CONFIRM_TIMEOUT_MS
  const nowMs = useZhiweiClock(
    item.status === 'pending' || item.status === 'running',
    item.status === 'running' ? 500 : 1000,
  )
  const [paramsExpanded, setParamsExpanded] = useState(false)
  const [receiptOpen, setReceiptOpen] = useState(false)
  const [denyOpen, setDenyOpen] = useState(false)
  const [reason, setReason] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const inFlightRef = useRef(false)

  const isQuestion = item.name === 'AskUserQuestion'
  const isPlan = item.name === 'ExitPlanMode'
  const questions = useMemo(() => (isQuestion ? parseAskUserQuestions(item.input) : []), [isQuestion, item.input])
  const hasStructuredQuestions = isQuestion && questions.length > 0
  const planMd = useMemo(() => (isPlan ? extractExitPlanMarkdown(item.input) : ''), [isPlan, item.input])

  const questionSignature = `${item.tool_use_id}:${questions.map((q) => q.question).join('|')}`
  const [prevQSig, setPrevQSig] = useState(questionSignature)
  const [drafts, setDrafts] = useState<QuestionDraft[]>(() => createInitialQuestionDrafts(questions))
  if (prevQSig !== questionSignature) {
    setPrevQSig(questionSignature)
    setDrafts(createInitialQuestionDrafts(questions))
  }

  const updateDraft = useCallback((idx: number, updater: (prev: QuestionDraft) => QuestionDraft) => {
    setDrafts((prev) => prev.map((d, i) => (i === idx ? updater(d) : d)))
  }, [])

  const builtAnswers = useMemo(() => buildAskUserAnswers(questions, drafts), [questions, drafts])
  const canSubmitAnswers = isAskUserSubmittable(questions, drafts)

  const left = item.startedAt
    ? Math.max(0, Math.ceil((timeoutMs - Math.max(0, nowMs - item.startedAt)) / 1000))
    : Math.ceil(timeoutMs / 1000)

  const execSec = item.execStartedAt ? Math.max(0, Math.floor(Math.max(0, nowMs - item.execStartedAt) / 1000)) : 0

  const targetTurnId = (item.turnId || turnId || '').trim() || undefined
  const hasTurnId = Boolean(targetTurnId)

  const decide = useCallback(
    async (decision: 'allow' | 'allow_always' | 'deny', answers?: Record<string, string>) => {
      // 同步守卫：submitting 是渲染后才更新的状态，连发的第二次（按键自动重复、回车连按）可能赶在重渲染前进来
      if (submitting || inFlightRef.current) return
      if (!targetTurnId) {
        message.warning('缺少目标回合标识（turn_id），无法提交审批决策')
        return
      }
      inFlightRef.current = true
      setSubmitting(true)
      const denyReason = decision === 'deny' ? reason.trim() || undefined : undefined
      try {
        await confirmTool({
          session_id: sessionId,
          turn_id: targetTurnId,
          tool_use_id: item.tool_use_id,
          decision,
          reason: denyReason,
          ...(answers !== undefined ? { answers } : {}),
        })
        onDecided?.(item.tool_use_id, decision, denyReason, answers, targetTurnId)
      } catch (e) {
        if (isTurnMismatchError(e)) {
          message.warning('该审批请求已不属于当前回合，当前新回合不受影响')
          return
        }
        const err = e as Error & { code?: string }
        const msg = err.message
        message.error(msg)
        if (
          err.code === 'confirm_not_pending' ||
          msg.includes('无对应的挂起确认') ||
          msg.includes('未找到对应的待确认工具调用')
        ) {
          onStale(item.tool_use_id, targetTurnId)
        }
      } finally {
        inFlightRef.current = false
        setSubmitting(false)
      }
    },
    [item.tool_use_id, sessionId, targetTurnId, reason, submitting, message, onStale, onDecided],
  )

  const isPending = item.status === 'pending'
  const isRunning = item.status === 'running'
  const isSettled = !isPending && !isRunning
  const clientRisk = useMemo(() => evaluateClientDecisionRisk(item.name, item.input), [item.name, item.input])
  const isSecretOob = clientRisk.isSecretOob

  const previewReqKey = `${item.tool_use_id}:${item.status}:${clientRisk.previewable ? '1' : '0'}`
  const [prevPreviewKey, setPrevPreviewKey] = useState(previewReqKey)
  const [previewState, setPreviewState] = useState<{
    loading: boolean
    data: K8sToolPreviewResponse | null
    error: string | null
  }>(() => ({
    loading: isPending && clientRisk.previewable,
    data: null,
    error: null,
  }))
  if (prevPreviewKey !== previewReqKey) {
    setPrevPreviewKey(previewReqKey)
    setPreviewState({
      loading: isPending && clientRisk.previewable,
      data: null,
      error: null,
    })
  }

  useEffect(() => {
    if (!isPending || !clientRisk.previewable) return
    let cancelled = false
    const cluster = extractTargetCluster(item.input)
    previewK8sTool({
      session_id: sessionId || undefined,
      tool_name: toolShortName(item.name),
      tool_input: item.input,
      ...(cluster ? { cluster } : {}),
    })
      .then((data) => {
        if (!cancelled) setPreviewState({ loading: false, data, error: null })
      })
      .catch((e: Error) => {
        if (!cancelled) setPreviewState({ loading: false, data: null, error: e.message })
      })
    return () => {
      cancelled = true
    }
  }, [isPending, clientRisk.previewable, item.tool_use_id, item.name, item.input, sessionId])

  const preview = previewState.data
  const shortName = toolShortName(item.name)
  const isHostExec = shortName === 'host_exec'
  const readonlyGuard = useMemo(() => resolveDecisionReadonlyPerm(item.name, item.input), [item.name, item.input])
  const hostExecMeta = useMemo(
    () =>
      isHostExec
        ? extractHostExecCardMeta(
            item.input,
            item.shellInspection,
            preview as unknown as Record<string, unknown> | null,
            item.grayzoneReason,
          )
        : null,
    [isHostExec, item.input, item.shellInspection, preview, item.grayzoneReason],
  )
  const isHighRisk =
    !isQuestion &&
    !isPlan &&
    (clientRisk.riskLevel === 'high' ||
      Boolean(item.riskWarning) ||
      Boolean(preview?.blocked) ||
      preview?.risk_level === 'high' ||
      Boolean(preview?.system_namespace) ||
      Boolean(hostExecMeta?.requireHoldConfirm) ||
      Boolean(hostExecMeta?.isControlPlane))
  const singleApprovalOnly = isHostExec
    ? isSingleApprovalOnlyTool(item.name, item.input, {
        itemSingleApprovalOnly: item.singleApprovalOnly,
        previewSingleApprovalOnly: preview ? preview.single_approval_only : undefined,
        hostExecTierNum: hostExecMeta?.tierNum ?? null,
      })
    : clientRisk.singleApprovalOnly ||
      Boolean(item.singleApprovalOnly) ||
      Boolean(preview?.single_approval_only)
  const isPreviewBlocked = previewState.loading || Boolean(preview?.blocked)

  const label = describeTool(item.name, item.input)
  const showShortName = label.known && shortName !== label.text
  const targetMeta = extractTargetMeta(item.input)
  const fullJson = formatPrettyInput(item.input, 4000)
  const jsonLines = fullJson.split('\n')
  const isLongParams = jsonLines.length > 6 || fullJson.length > 320
  const planLines = planMd ? planMd.split('\n') : []
  const isLongPlan = Boolean(planMd && (planLines.length > 12 || planMd.length > 600))
  const showExpandToggle = hasStructuredQuestions || (isPending && isSecretOob)
    ? false
    : isPlan && planMd
      ? isLongPlan
      : isLongParams
  const displayedJson =
    isLongParams && !paramsExpanded
      ? `${jsonLines.slice(0, 6).join('\n').slice(0, 320)}${fullJson.length > 320 || jsonLines.length > 6 ? '\n...' : ''}`
      : fullJson

  // ===== 终态（Completed / Error / Denied / Timeout）：收敛为紧凑单行回执条 =====
  if (isSettled) {
    const statusDotProps =
      item.status === 'done'
        ? { kind: 'ready' as const }
        : item.status === 'error'
          ? { kind: 'error' as const }
          : item.status === 'timeout'
            ? { color: 'var(--cds-warning)' }
            : { color: 'var(--cds-text-tertiary)' }

    const badgeConfig =
      item.status === 'done'
        ? {
            icon: <Check size={10} />,
            text: item.decision === 'allow_always' ? '本会话已放行' : '已批准执行',
            bg: 'var(--cds-tint-success)',
            color: 'var(--cds-success)',
          }
        : item.status === 'error'
          ? {
              icon: <X size={10} />,
              text: '执行失败',
              bg: 'var(--cds-tint-error)',
              color: 'var(--cds-error)',
            }
          : item.status === 'timeout'
            ? {
                icon: null,
                text: '已超时取消',
                bg: 'var(--cds-tint-warning)',
                color: 'var(--cds-warning)',
              }
            : {
                icon: null,
                text: '已拒绝',
                bg: 'var(--cds-alpha-2)',
                color: 'var(--cds-text-tertiary)',
              }

    const outBadge = resultBadge(item.preview)
    const durText = formatDurationMs(item.durationMs)

    return (
      <div
        data-cds="McpToolDecisionCard"
        data-confirm-id={item.tool_use_id}
        data-status={item.status}
        style={{
          margin: '6px 0',
          borderRadius: 9,
          background: 'var(--cds-surface-2)',
          boxShadow: 'var(--cds-panel-shadow)',
          overflow: 'hidden',
        }}
      >
        <button
          type="button"
          aria-expanded={receiptOpen}
          onClick={() => setReceiptOpen((v) => !v)}
          style={{
            width: '100%',
            display: 'flex',
            alignItems: 'center',
            gap: 8,
            padding: '8px 12px',
            border: 'none',
            background: 'transparent',
            textAlign: 'left',
            fontFamily: 'inherit',
            cursor: 'pointer',
            userSelect: 'none',
          }}
        >
          <StatusDot {...statusDotProps} />
          <span
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 4,
              fontSize: 11,
              fontWeight: 'var(--cds-wght-semibold, 580)',
              padding: '2px 7px',
              borderRadius: 999,
              background: badgeConfig.bg,
              color: badgeConfig.color,
              flexShrink: 0,
            }}
          >
            {badgeConfig.icon}
            <span>{badgeConfig.text}</span>
          </span>
          <span
            style={{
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
          {showShortName && (
            <span
              style={{
                fontFamily: MONO,
                fontSize: 12,
                color: 'var(--cds-text-tertiary)',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
                flex: 1,
                minWidth: 0,
              }}
            >
              {shortName}
            </span>
          )}
          {!showShortName && <span style={{ flex: 1 }} />}
          {outBadge && (
            <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}>
              {outBadge}
            </span>
          )}
          {durText && (
            <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}>
              {durText}
            </span>
          )}
          <ChevronDown
            size={11}
            style={{
              color: 'var(--cds-text-tertiary)',
              transition: 'transform var(--cds-dur-snap) var(--cds-ease-swift)',
              transform: receiptOpen ? 'rotate(180deg)' : 'none',
              flexShrink: 0,
            }}
          />
        </button>

        <div className="cds-grid-collapse" data-open={receiptOpen ? 'true' : 'false'}>
          <div className="cds-grid-collapse-inner">
            <div
              style={{
                padding: '8px 12px 12px',
                borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
              }}
            >
              <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 4 }}>
                调用参数
              </div>
              <pre
                className="cds-sandbox"
                style={{
                  margin: 0,
                  padding: '8px 10px',
                  fontFamily: MONO,
                  fontSize: 12,
                  color: 'var(--cds-text-secondary)',
                  whiteSpace: 'pre-wrap',
                  wordBreak: 'break-word',
                  maxHeight: 160,
                  overflowY: 'auto',
                }}
              >
                {fullJson}
              </pre>
              {item.preview && (
                <>
                  <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', margin: '8px 0 4px' }}>
                    {item.status === 'denied' || item.status === 'timeout' ? '状态说明' : '执行输出'}
                    {item.truncated && (
                      <span
                        className="tabular-nums"
                        style={{ marginLeft: 6, fontWeight: 'var(--cds-wght-semibold, 580)', color: 'var(--cds-warning)' }}
                      >
                        已截断{item.fullLen ? `（原始 ${item.fullLen} 字符）` : ''}
                      </span>
                    )}
                  </div>
                  <pre
                    className="cds-sandbox"
                    style={{
                      margin: 0,
                      padding: '8px 10px',
                      fontFamily: MONO,
                      fontSize: 12,
                      color: item.status === 'error' ? 'var(--cds-error)' : 'var(--cds-text-secondary)',
                      whiteSpace: 'pre-wrap',
                      wordBreak: 'break-word',
                      maxHeight: 220,
                      overflowY: 'auto',
                    }}
                  >
                    {item.preview}
                  </pre>
                </>
              )}
            </div>
          </div>
        </div>
      </div>
    )
  }

  // ===== Pending 态（等待选择/授权）与 Running 态（批准后执行中） =====
  const pendingBadge = isHighRisk
    ? {
        bg: 'var(--cds-tint-error)',
        color: 'var(--cds-error)',
        text: '高风险 · 需单次确认',
        leftBar: '3px solid var(--cds-error)',
      }
    : (PENDING_BADGE_BY_TOOL[item.name] ?? DEFAULT_PENDING_BADGE)

  const targetCluster = extractTargetCluster(item.input)
  const targetNs =
    item.input && typeof item.input === 'object' && !Array.isArray(item.input) && typeof (item.input as Record<string, unknown>).namespace === 'string'
      ? ((item.input as Record<string, unknown>).namespace as string).trim()
      : ''

  return (
    <div
      data-cds="McpToolDecisionCard"
      data-confirm-id={item.tool_use_id}
      data-status={item.status}
      className="relative"
      style={{
        margin: '10px 0',
        borderRadius: 'var(--radius-card)',
        background: 'var(--cds-surface-2)',
        boxShadow: 'var(--cds-panel-shadow)',
        borderLeft: isPending ? pendingBadge.leftBar : '3px solid var(--cds-info)',
        overflow: 'hidden',
      }}
    >
      {isPending && !reduced && (
        <div aria-hidden="true" className="pointer-events-none absolute inset-0 rounded-[inherit] overflow-hidden">
          <BorderBeam
            size="pulse-inner"
            active
            theme={app?.resolvedTheme ?? 'dark'}
            colorVariant={isHighRisk ? 'sunset' : 'gold'}
            strength={0.55}
            className="w-full h-full"
          >
            <span className="block w-full h-full rounded-[inherit]" />
          </BorderBeam>
        </div>
      )}
      {/* 头部状态与工具描述 */}
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          flexWrap: 'wrap',
          gap: 8,
          padding: '10px 14px 8px',
        }}
      >
        {isPending ? <PulseRunningDot /> : <Spinner size={12} />}

        <AgentGate
          riskLevel={isHighRisk ? 'high' : 'standard'}
          status={isPending ? 'pending' : 'approved'}
          label={
            isPending
              ? pendingBadge.text
              : item.decision === 'allow_always'
                ? '已放行 · 执行中'
                : '已批准 · 执行中'
          }
        />

        <span
          style={{
            fontSize: 14,
            fontWeight: 'var(--cds-wght-semibold, 580)',
            color: 'var(--cds-text-primary)',
            minWidth: 0,
          }}
        >
          {label.text}
        </span>

        {showShortName && (
          <span
            style={{
              fontFamily: MONO,
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            {shortName}
          </span>
        )}

        <span style={{ flex: 1 }} />

        {isPending ? (
          <span
            className="tabular-nums"
            title={isQuestion ? '作答等待剩余时间' : '授权等待剩余时间'}
            style={{
              fontSize: 12,
              fontWeight: 500,
              color: left < 60 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)',
              flexShrink: 0,
            }}
          >
            剩余 {formatCountdown(left)}
          </span>
        ) : (
          <span
            className="tabular-nums"
            style={{
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
              flexShrink: 0,
            }}
          >
            {execSec}s
          </span>
        )}

        {showExpandToggle && (
          <CdsButton
            size="xs"
            variant="ghost"
            className="tabular-nums"
            icon={paramsExpanded ? <ChevronUp size={10} /> : <ChevronDown size={10} />}
            iconPosition="right"
            onClick={() => setParamsExpanded((v) => !v)}
            style={{ flexShrink: 0, fontSize: 12 }}
          >
            {isPlan && planMd
              ? paramsExpanded
                ? '收起方案'
                : '展开完整方案'
              : paramsExpanded
                ? '收起参数'
                : `展开完整参数 (${jsonLines.length} 行)`}
          </CdsButton>
        )}
      </div>

      {/* 整个待决交互子树（含快捷键监听、表单、拒绝原因输入与审批按钮）统一置于 ReadonlyDisabled 内 Fail-Closed */}
      <ReadonlyDisabled
        perm={readonlyGuard.perm}
        scopeLevel={readonlyGuard.scopeLevel}
        cluster={readonlyGuard.scopeLevel === 'platform' ? undefined : (targetCluster || undefined)}
        namespace={readonlyGuard.scopeLevel === 'platform' || readonlyGuard.scopeLevel === 'cluster' ? undefined : (targetNs || undefined)}
      >
        <McpPendingInteraction
          isPending={isPending}
          isHighRisk={isHighRisk}
          isPlan={isPlan}
          isQuestion={isQuestion}
          isSecretOob={isSecretOob}
          isPreviewBlocked={isPreviewBlocked}
          singleApprovalOnly={singleApprovalOnly}
          hasStructuredQuestions={hasStructuredQuestions}
          hasTurnId={hasTurnId}
          hotkeyEnabled={hotkeyEnabled}
          readOnly={readOnly}
          submitting={submitting}
          denyOpen={denyOpen}
          reason={reason}
          sessionId={sessionId}
          targetTurnId={targetTurnId}
          toolUseId={item.tool_use_id}
          input={item.input}
          questions={questions}
          drafts={drafts}
          builtAnswers={builtAnswers}
          canSubmitAnswers={canSubmitAnswers}
          onReasonChange={setReason}
          onDenyOpenChange={setDenyOpen}
          onUpdateDraft={updateDraft}
          onDecide={decide}
          bodyContent={
            isPlan && planMd ? (
              <div style={{ padding: '0 14px 10px' }}>
                <div
                  style={{
                    padding: '10px 12px',
                    borderRadius: 8,
                    background: 'var(--cds-surface-1)',
                    boxShadow: 'var(--cds-sandbox-shadow)',
                    maxHeight: paramsExpanded ? 520 : 280,
                    overflowY: 'auto',
                  }}
                >
                  <Markdown text={planMd} embeddedSurface />
                </div>
              </div>
            ) : (
              <>
                {isPending && (clientRisk.previewable || isHighRisk || Boolean(preview) || Boolean(previewState.error)) && (
                  <ToolPreviewBanner
                    preview={preview}
                    loading={previewState.loading}
                    error={previewState.error}
                    clientRisk={clientRisk}
                    sidecarRiskWarning={item.riskWarning}
                  />
                )}

                {isHostExec && hostExecMeta && (
                  <div
                    data-cds="HostExecDecisionDetails"
                    className="flex flex-col gap-2 px-3.5 pb-2.5"
                  >
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span
                        className="inline-flex items-center gap-1.5 rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-2 py-1 text-caption text-[var(--cds-text-primary)]"
                        style={{ fontFamily: MONO }}
                      >
                        <span className="text-[var(--cds-text-tertiary)]">目标主机</span>
                        <span>{hostExecMeta.hostLabel}</span>
                      </span>
                      {hostExecMeta.isRootUser && (
                        <Badge size="sm" tone="warning">
                          root 会话
                        </Badge>
                      )}
                      {hostExecMeta.isControlPlane && (
                        <Badge size="sm" tone="error">
                          control_plane
                        </Badge>
                      )}
                      {hostExecMeta.tierLabel && (
                        <Badge
                          size="sm"
                          tone={
                            hostExecMeta.tierNum === 3 || hostExecMeta.tierNum === 2
                              ? 'error'
                              : hostExecMeta.tierNum === 1
                                ? 'warning'
                                : 'success'
                          }
                        >
                          {hostExecMeta.tierLabel}
                        </Badge>
                      )}
                    </div>

                    {hostExecMeta.command && (
                      <pre
                        className="cds-sandbox m-0 max-h-40 overflow-y-auto whitespace-pre-wrap break-all px-3 py-2 text-footnote leading-[1.55] text-[var(--cds-text-primary)]"
                        style={{ fontFamily: MONO }}
                      >
                        {hostExecMeta.command}
                      </pre>
                    )}

                    {(hostExecMeta.binaries.length > 0 || hostExecMeta.touchedPaths.length > 0) && (
                      <div className="flex flex-wrap items-center gap-1.5 text-caption">
                        {hostExecMeta.binaries.map((bin) => (
                          <span
                            key={`bin:${bin}`}
                            className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-1.5 py-0.5 text-[var(--cds-text-secondary)]"
                            style={{ fontFamily: MONO }}
                          >
                            bin:{bin}
                          </span>
                        ))}
                        {hostExecMeta.touchedPaths.map((p) => (
                          <span
                            key={`path:${p}`}
                            className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-1.5 py-0.5 text-[var(--cds-text-secondary)]"
                            style={{ fontFamily: MONO }}
                          >
                            {p}
                          </span>
                        ))}
                      </div>
                    )}

                    {(hostExecMeta.reason || hostExecMeta.grayzoneReason) && (
                      <div
                        className={`rounded-[var(--cds-radius)] px-2.5 py-1.5 text-caption leading-relaxed ${
                          hostExecMeta.requireHoldConfirm
                            ? 'bg-[var(--cds-tint-error)] text-[var(--cds-error)]'
                            : 'bg-[var(--cds-surface-3)] text-[var(--cds-text-secondary)]'
                        }`}
                      >
                        {hostExecMeta.reason && <div>{hostExecMeta.reason}</div>}
                        {hostExecMeta.grayzoneReason && (
                          <div className={hostExecMeta.reason ? 'mt-1' : undefined}>
                            灰区评估：{hostExecMeta.grayzoneReason}
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )}

                {!isHostExec && targetMeta.length > 0 && (
                  <div
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      flexWrap: 'wrap',
                      gap: 6,
                      padding: '0 14px 8px',
                    }}
                  >
                    {targetMeta.map((m) => (
                      <span
                        key={`${m.key}:${m.value}`}
                        style={{
                          display: 'inline-flex',
                          alignItems: 'center',
                          gap: 5,
                          padding: '2px 8px',
                          borderRadius: 6,
                          background: 'var(--cds-surface-3)',
                          fontSize: 12,
                          color: 'var(--cds-text-secondary)',
                        }}
                      >
                        <span style={{ color: 'var(--cds-text-tertiary)' }}>{m.key}</span>
                        <span className="tabular-nums" style={{ fontFamily: MONO, color: 'var(--cds-text-primary)' }}>
                          {m.value}
                        </span>
                      </span>
                    ))}
                  </div>
                )}

                <div style={{ padding: '0 14px 10px' }}>
                  <pre
                    className="cds-sandbox"
                    style={{
                      margin: 0,
                      padding: '8px 11px',
                      fontFamily: MONO,
                      fontSize: 12,
                      lineHeight: 1.55,
                      color: 'var(--cds-text-secondary)',
                      whiteSpace: 'pre-wrap',
                      wordBreak: 'break-word',
                      maxHeight: paramsExpanded ? 260 : 148,
                      overflowY: 'auto',
                    }}
                  >
                    {displayedJson}
                  </pre>
                </div>
              </>
            )
          }
        />
      </ReadonlyDisabled>
    </div>
  )
}
