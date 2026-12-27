// Extracted HITL decision action bar and fail-closed pending interaction subtree from McpToolDecisionCard.tsx.
// Strictly fail-closed under ReadonlyDisabled / useReadonly() / readOnly prop.
// High-risk write tools require HoldButton (2000ms linear / 200ms ease-out) and forbid single-key `A` bypass.
import { useEffect } from 'react'
import { Check, X } from 'lucide-react'
import type { NormalizedUserQuestion, QuestionDraft } from '../../lib/askUserQuestionModel'
import { HoldButton } from '../motion/HoldButton'
import { CdsButton } from '../ui'
import { Input } from '../ui/input'
import { useReadonly } from '../ui/readonly-context'
import { useMessage } from '../ui/use-message'
import { AskUserQuestionForm } from './AskUserQuestionForm'
import { SecretUpdateDecisionForm } from './SecretUpdateDecisionForm'

export interface McpDecisionActionBarProps {
  isHighRisk: boolean
  readOnly?: boolean
  busy?: boolean
  disabled?: boolean
  allowDisabled?: boolean
  omitAllow?: boolean
  allowLabel?: string
  allowAlwaysLabel?: string
  denyLabel?: string
  onAllow: () => void
  onAllowAlways?: () => void
  onDeny: () => void
  holdHint?: string
}

export function McpDecisionActionBar({
  isHighRisk,
  readOnly = false,
  busy = false,
  disabled = false,
  allowDisabled = false,
  omitAllow = false,
  allowLabel = '允许一次',
  allowAlwaysLabel = '本会话始终允许',
  denyLabel = '拒绝',
  onAllow,
  onAllowAlways,
  onDeny,
  holdHint = '高危操作：请长按 2 秒确认（不可单键 A 绕过）',
}: McpDecisionActionBarProps) {
  const ctxReadonly = useReadonly()
  const effectiveReadonly = Boolean(ctxReadonly || readOnly)
  const locked = Boolean(effectiveReadonly || busy || disabled)

  return (
    <div
      data-cds="McpDecisionActionBar"
      data-high-risk={isHighRisk ? 'true' : 'false'}
      data-readonly={effectiveReadonly ? 'true' : 'false'}
      className="flex flex-wrap items-center gap-2"
    >
      {omitAllow ? (
        <span className="text-[11px] text-[var(--cds-text-tertiary)]">
          请先在上方安全表单完成凭据提交
        </span>
      ) : isHighRisk ? (
        <div className="inline-flex flex-col gap-1">
          <HoldButton
            holdLabel="继续按住确认…"
            variant="danger"
            size="sm"
            disabled={locked || allowDisabled}
            loading={busy}
            durationMs={2000}
            ariaLabel={`${allowLabel}（高危操作，请长按 2 秒确认）`}
            onConfirm={onAllow}
          >
            {allowLabel}
          </HoldButton>
          {!effectiveReadonly && (
            <span className="text-[11px] text-[var(--cds-warning)]">{holdHint}</span>
          )}
        </div>
      ) : (
        <CdsButton
          size="sm"
          variant="primary"
          disabled={locked || allowDisabled}
          loading={busy}
          icon={<Check size={13} aria-hidden="true" />}
          onClick={onAllow}
        >
          {allowLabel}
        </CdsButton>
      )}

      {!isHighRisk && !omitAllow && onAllowAlways && (
        <CdsButton
          size="sm"
          variant="secondary"
          disabled={locked || allowDisabled}
          onClick={onAllowAlways}
        >
          {allowAlwaysLabel}
        </CdsButton>
      )}

      <CdsButton
        size="sm"
        variant="ghost"
        disabled={locked}
        icon={<X size={13} aria-hidden="true" />}
        onClick={onDeny}
      >
        {denyLabel}
      </CdsButton>

      {effectiveReadonly && (
        <span className="text-[11px] text-[var(--cds-text-muted)]">
          当前为只读权限或历史会话，无法执行审批操作
        </span>
      )}
    </div>
  )
}

export interface McpPendingInteractionProps {
  isPending: boolean
  isHighRisk: boolean
  isPlan: boolean
  isQuestion: boolean
  isSecretOob: boolean
  isPreviewBlocked: boolean
  singleApprovalOnly: boolean
  hasStructuredQuestions: boolean
  hasTurnId: boolean
  hotkeyEnabled: boolean
  readOnly: boolean
  submitting: boolean
  denyOpen: boolean
  reason: string
  sessionId: string
  targetTurnId?: string
  toolUseId: string
  input: unknown
  questions: readonly NormalizedUserQuestion[]
  drafts: readonly QuestionDraft[]
  builtAnswers: Record<string, string>
  canSubmitAnswers: boolean
  bodyContent?: React.ReactNode
  onReasonChange: (next: string) => void
  onDenyOpenChange: (open: boolean) => void
  onUpdateDraft: (idx: number, updater: (prev: QuestionDraft) => QuestionDraft) => void
  onDecide: (decision: 'allow' | 'allow_always' | 'deny', answers?: Record<string, string>) => Promise<void> | void
}

/**
 * Owns ALL interactive pending controls and A/S/D hotkeys inside `<ReadonlyDisabled>`.
 * Reads `useReadonly()` directly so cluster/namespace RBAC and global readonly lock
 * both pointer actions and keyboard shortcuts fail-closed.
 */
export function McpPendingInteraction({
  isPending,
  isHighRisk,
  isPlan,
  isQuestion,
  isSecretOob,
  isPreviewBlocked,
  singleApprovalOnly,
  hasStructuredQuestions,
  hasTurnId,
  hotkeyEnabled,
  readOnly,
  submitting,
  denyOpen,
  reason,
  sessionId,
  targetTurnId,
  toolUseId,
  input,
  questions,
  drafts,
  builtAnswers,
  canSubmitAnswers,
  bodyContent,
  onReasonChange,
  onDenyOpenChange,
  onUpdateDraft,
  onDecide,
}: McpPendingInteractionProps) {
  const ctxReadonly = useReadonly()
  const effectiveReadonly = Boolean(ctxReadonly || readOnly)
  const message = useMessage()

  const safeDecide = (decision: 'allow' | 'allow_always' | 'deny', answers?: Record<string, string>) => {
    if (effectiveReadonly) return
    void onDecide(decision, answers)
  }

  // Pending 态且焦点不在输入控件时支持 A / S / D 快捷键决策（AskUserQuestion、Secret OOB 与只读模式屏蔽单键误提交；高危禁单键 A 绕过）
  useEffect(() => {
    if (
      !isPending ||
      !hotkeyEnabled ||
      !hasTurnId ||
      denyOpen ||
      submitting ||
      hasStructuredQuestions ||
      effectiveReadonly
    ) {
      return
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey) return
      const target = e.target as HTMLElement | null
      if (
        target &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable)
      ) {
        return
      }
      const key = e.key.toLowerCase()
      if (e.repeat && (key === 'a' || key === 's')) return
      if (key === 'a' && !isPreviewBlocked && !isSecretOob) {
        if (isHighRisk) {
          e.preventDefault()
          message.warning('高危操作不可通过单键 A 批准，请长按确认按钮 2 秒')
          return
        }
        e.preventDefault()
        void onDecide('allow')
      } else if (key === 's' && !isPreviewBlocked && !isPlan && !isQuestion && !singleApprovalOnly && !isSecretOob && !isHighRisk) {
        e.preventDefault()
        void onDecide('allow_always')
      } else if (key === 'd') {
        e.preventDefault()
        onDenyOpenChange(true)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [
    isPending,
    hotkeyEnabled,
    hasTurnId,
    denyOpen,
    submitting,
    hasStructuredQuestions,
    effectiveReadonly,
    isHighRisk,
    isPlan,
    isQuestion,
    isPreviewBlocked,
    isSecretOob,
    singleApprovalOnly,
    onDecide,
    onDenyOpenChange,
    message,
  ])

  const denyLocked = effectiveReadonly || !hasTurnId

  return (
    <>
      {hasStructuredQuestions ? (
        <AskUserQuestionForm
          questions={questions}
          drafts={drafts}
          disabled={!isPending || submitting || !hasTurnId || effectiveReadonly}
          showCustomInput={isPending && !effectiveReadonly}
          onUpdateDraft={onUpdateDraft}
          onSubmitEnter={() => {
            if (canSubmitAnswers && !submitting && hasTurnId && !effectiveReadonly) {
              safeDecide('allow', builtAnswers)
            }
          }}
        />
      ) : isPending && isSecretOob ? (
        <SecretUpdateDecisionForm
          sessionId={sessionId}
          turnId={targetTurnId}
          toolUseId={toolUseId}
          input={input}
          disabled={submitting || denyOpen || !hasTurnId || effectiveReadonly}
          onCommitted={(ticketId) => {
            if (!effectiveReadonly) void onDecide('allow', { ticket_id: ticketId })
          }}
        />
      ) : (
        bodyContent
      )}

      {isPending && (
        <div
          style={{
            padding: '8px 14px 11px',
            borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            background: 'var(--cds-surface-3)',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'flex-end',
            flexWrap: 'wrap',
            gap: 8,
          }}
        >
          {hasStructuredQuestions ? (
            <>
              <CdsButton
                size="sm"
                variant="secondary"
                disabled={submitting || !hasTurnId || effectiveReadonly}
                onClick={() => safeDecide('allow', {})}
                style={{ fontSize: 13 }}
              >
                跳过提问
              </CdsButton>
              <CdsButton
                size="sm"
                variant="primary"
                disabled={!canSubmitAnswers || submitting || !hasTurnId || effectiveReadonly}
                loading={submitting}
                onClick={() => safeDecide('allow', builtAnswers)}
                style={{ fontSize: 13, boxShadow: 'none' }}
              >
                提交回答
              </CdsButton>
            </>
          ) : denyOpen && !effectiveReadonly ? (
            <>
              <Input
                size="small"
                value={reason}
                disabled={effectiveReadonly}
                onValueChange={(v) => onReasonChange(v)}
                onPressEnter={() => safeDecide('deny')}
                placeholder={isPlan ? '想让 Agent 补充调研什么？按 Enter 提交' : '可选填拒绝原因反馈给 Agent，按 Enter 提交'}
                autoFocus
                style={{ flex: '1 1 200px', minWidth: 0, fontSize: 13 }}
              />
              <CdsButton
                size="sm"
                variant={isPlan ? 'primary' : 'secondary'}
                disabled={denyLocked || undefined}
                loading={submitting}
                onClick={() => safeDecide('deny')}
                style={{
                  fontSize: 13,
                  boxShadow: 'none',
                  color: isPlan ? undefined : 'var(--cds-error)',
                }}
              >
                {isPlan ? '提交并继续调研' : '确认拒绝'}
              </CdsButton>
              <CdsButton
                size="sm"
                variant="ghost"
                disabled={effectiveReadonly || undefined}
                onClick={() => onDenyOpenChange(false)}
                style={{ fontSize: 13 }}
              >
                取消
              </CdsButton>
            </>
          ) : (
            <McpDecisionActionBar
              isHighRisk={isHighRisk}
              readOnly={readOnly}
              busy={submitting}
              omitAllow={isSecretOob}
              disabled={!hasTurnId}
              allowDisabled={isPreviewBlocked}
              allowLabel={
                isPlan
                  ? '批准方案并执行'
                  : isHighRisk
                    ? '长按 2s 批准'
                    : `单次批准${hotkeyEnabled ? ' (A)' : ''}`
              }
              allowAlwaysLabel={`本会话放行${hotkeyEnabled ? ' (S)' : ''}`}
              denyLabel={`${isPlan ? '继续调研' : '拒绝'}${hotkeyEnabled ? ' (D)' : ''}`}
              onAllow={() => {
                if (!isSecretOob) safeDecide('allow')
              }}
              onAllowAlways={
                !isPlan && !isQuestion && !singleApprovalOnly && !isSecretOob
                  ? () => safeDecide('allow_always')
                  : undefined
              }
              onDeny={() => {
                if (!effectiveReadonly) onDenyOpenChange(true)
              }}
            />
          )}
        </div>
      )}
    </>
  )
}
