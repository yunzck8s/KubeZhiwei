// 双栏对照会话栏。
import { X } from 'lucide-react'
import type { AiProvider, AiSession, TroubleshootingExperience } from '../../api/ai'
import { Alert } from '../../components/ui/alert'
import { formatSessionDisplayTitle } from '../../lib/sessionListModel'
import type { SessionRuntimeState } from '../../stores/useZhiweiStore'
import { ZhiweiThread } from './ZhiweiThread'
import { ZwBadge, ZwButton } from './ui/primitives'

export interface ZhiweiSplitColumnProps {
  splitSessionId: string
  splitSessionObj: AiSession | null
  splitRuntime: SessionRuntimeState
  splitTargetTurnId?: string
  readOnly: boolean
  providers: AiProvider[]
  switchFor: number | null
  switchPid: string
  summarizeNowPrompt: string
  onClose: () => void
  onRetryHistory: () => void
  onEditResend: (clean: string) => void
  onSendPrompt: (prompt: string) => void
  onStop: () => void
  onOpenArtifact: (path: string) => void
  onNavigate: (href: string) => void
  onMarkConfirmStale: (tid: string, turnId?: string) => void
  onConfirmDecided: (
    tid: string,
    dec: 'allow' | 'allow_always' | 'deny',
    reason?: string,
    answers?: Record<string, string>,
    turnId?: string,
  ) => void
  onChangeSwitchPid: (pid: string) => void
  onStartSwitch: (idx: number) => void
  onConfirmSwitch: () => void
  onCancelSwitch: () => void
  onContinueMaxTurns: () => void
  onExperiencePublished: (updated: TroubleshootingExperience) => void
  onOpenMemoryPanel: (tab?: 'personal' | 'experiences') => void
  onOpenModelPicker: () => void
  onOpenModelsPanel: () => void
  onErrorNotice: (msg: string) => void
}

export function ZhiweiSplitColumn({
  splitSessionId,
  splitSessionObj,
  splitRuntime,
  splitTargetTurnId,
  readOnly,
  providers,
  switchFor,
  switchPid,
  summarizeNowPrompt,
  onClose,
  onRetryHistory,
  onEditResend,
  onSendPrompt,
  onStop,
  onOpenArtifact,
  onNavigate,
  onMarkConfirmStale,
  onConfirmDecided,
  onChangeSwitchPid,
  onStartSwitch,
  onConfirmSwitch,
  onCancelSwitch,
  onContinueMaxTurns,
  onExperiencePublished,
  onOpenMemoryPanel,
  onOpenModelPicker,
  onOpenModelsPanel,
  onErrorNotice,
}: ZhiweiSplitColumnProps) {
  return (
    <div className="hidden xl:flex flex-1 min-w-0 min-h-0 flex-col border-l border-[var(--cds-border-subtle)] bg-[var(--cds-surface-1)]">
      <div className="h-11 px-3 flex items-center justify-between gap-2 border-b border-[var(--cds-border-subtle)] shrink-0">
        <div className="flex items-center gap-2 min-w-0">
          <ZwBadge tone="interact">对照栏</ZwBadge>
          <span className="text-body font-semibold text-[var(--cds-text-primary)] truncate">
            {splitSessionObj ? formatSessionDisplayTitle(splitSessionObj) : splitSessionId}
          </span>
        </div>
        <ZwButton
          variant="ghost"
          size="icon"
          aria-label="关闭对照栏"
          onClick={onClose}
        >
          <X size={14} aria-hidden="true" />
        </ZwButton>
      </div>
      {splitRuntime.historyError && (
        <div className="px-3 pt-2 shrink-0" data-cds="SplitHistoryErrorBanner">
          <Alert
            tone="error"
            showIcon
            title={`会话历史读取失败：${splitRuntime.historyError}`}
            action={
              <ZwButton variant="secondary" size="xs" onClick={onRetryHistory}>
                重试加载
              </ZwButton>
            }
          />
        </div>
      )}
      <ZhiweiThread
        sessionId={splitSessionId}
        messages={splitRuntime.messages}
        activeTurnId={splitTargetTurnId}
        streaming={splitRuntime.streaming}
        readOnly={readOnly}
        hideHistoryReadFailedAlert={Boolean(splitRuntime.historyError)}
        subagents={splitRuntime.subagents}
        subagentFallback={splitRuntime.subagentFallback}
        maxTurnsPaused={splitRuntime.maxTurnsPaused}
        quotaAlert={splitRuntime.quotaAlert}
        proposedExperiences={splitRuntime.proposedExperiences}
        usageBreakdown={splitRuntime.usageBreakdown}
        providers={providers}
        providerId={splitRuntime.pinnedModel?.provider_id ?? ''}
        switchFor={switchFor}
        switchPid={switchPid}
        onEditResend={onEditResend}
        onSendPrompt={onSendPrompt}
        onStop={onStop}
        onOpenArtifact={onOpenArtifact}
        onNavigate={onNavigate}
        onMarkConfirmStale={onMarkConfirmStale}
        onConfirmDecided={onConfirmDecided}
        onChangeSwitchPid={onChangeSwitchPid}
        onStartSwitch={onStartSwitch}
        onConfirmSwitch={onConfirmSwitch}
        onCancelSwitch={onCancelSwitch}
        onContinueMaxTurns={onContinueMaxTurns}
        onSummarizeNow={() => onSendPrompt(summarizeNowPrompt)}
        onExperiencePublished={onExperiencePublished}
        onOpenMemoryPanel={onOpenMemoryPanel}
        onOpenModelPicker={onOpenModelPicker}
        onOpenModelsPanel={onOpenModelsPanel}
        onErrorNotice={onErrorNotice}
      />
    </div>
  )
}
