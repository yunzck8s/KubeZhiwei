import type { AiProvider, Effort, PermissionMode, SteerMode } from '../../api/ai'
import { useOptionalAuth } from '../../context/AuthContext'
import { useMessage } from '../../components/ui/use-message'
import { EFFORTS } from '../../lib/effortLevels'
import { NEW_SESSION_ID, useZhiweiStore } from '../../stores/useZhiweiStore'
import { useZhiweiPromptSuggestions } from '../../stores/useZhiweiPromptSuggestions.ts'
import { canSendTurnControl } from './zhiweiTurnGuard'
import { ChatComposer } from '../../components/ai/ChatComposer'
import type { ComposerClientCommand, QueuedFailedMessage } from '../../components/ai/ChatComposer'
import type { PendingAttachment } from '../../components/ai/AttachmentChips'
import { ContextUsageBadge } from '../../components/ai/ContextUsageBadge'
import type { TokenUsageMetrics } from '../../components/ai/ModelSwitcherPopover'
import { EffortQuickSwitcher } from '../../components/ai/EffortQuickSwitcher'
import { AiCapabilityScopeBadge } from '../../components/ai/AiCapabilityScopeBadge'
import { PermissionPicker } from '../../components/ai/PermissionPicker'
import { SteerQueueDock } from '../../components/ai/SteerQueueDock'
import { ZhiweiModelPicker } from './ZhiweiModelPicker'
import { useStagedSteerQueue } from './useStagedSteerQueue'
import { SlashCommandMenu } from './SlashCommandMenu'

export interface ZhiweiComposerProps {
  onSubmit: (text: string) => void
  onSteer?: (text: string, mode: SteerMode, source?: 'draft' | 'staged') => Promise<boolean> | boolean | void
  steerQueue?: string[]
  followUpQueue?: string[]
  onCancel: () => void
  streaming: boolean
  hasMessages?: boolean
  turnId?: string | null
  readOnly?: boolean
  providersLoading?: boolean
  providers: AiProvider[]
  providerId: string
  modelId: string
  effort: Effort
  effortPulseNonce: number
  modelLocked: boolean
  onUnlockModelSwitch?: () => void
  modelPickerOpen?: boolean
  onModelPickerOpenChange?: (open: boolean) => void
  onPickModel: (providerId: string, modelId: string) => void
  onPickEffort: (effort: Effort) => void
  usageMetrics: TokenUsageMetrics
  permissionMode: PermissionMode
  canBypassPermissions: boolean
  allowedPermissionModes?: string[]
  allowPlatformShell?: boolean
  hasWriteTools?: boolean
  effectiveRoleSummary?: string
  authorizedNamespaces?: string[]
  allNamespaces?: boolean
  hostExecPolicy?: string
  hostExecTier0Policy?: string
  onChangePermissionMode: (mode: PermissionMode) => void
  attachments: PendingAttachment[]
  uploading: boolean
  onAddFiles: (files: File[]) => void
  onRemoveAttachment: (key: string) => void
  sessionId?: string
  cluster?: string
  namespaceOptions?: string[]
  knownWorkspaceFiles?: string[]
  onClientCommand?: (cmd: ComposerClientCommand) => void
  queuedError?: QueuedFailedMessage | null
  onRetryQueued?: () => void
  onDismissQueued?: () => void
  autoFocusNonce?: number
  popoverSide?: 'top' | 'bottom'
}

export function ZhiweiComposer({
  onSubmit,
  onSteer,
  steerQueue,
  followUpQueue,
  onCancel,
  streaming,
  hasMessages = false,
  turnId,
  readOnly = false,
  providersLoading = false,
  providers,
  providerId,
  modelId,
  effort,
  effortPulseNonce,
  modelLocked,
  onUnlockModelSwitch,
  modelPickerOpen,
  onModelPickerOpenChange,
  onPickModel,
  onPickEffort,
  usageMetrics,
  permissionMode,
  canBypassPermissions,
  allowedPermissionModes,
  allowPlatformShell = canBypassPermissions,
  hasWriteTools,
  effectiveRoleSummary,
  authorizedNamespaces,
  allNamespaces,
  hostExecPolicy,
  hostExecTier0Policy,
  onChangePermissionMode,
  attachments,
  uploading,
  onAddFiles,
  onRemoveAttachment,
  sessionId,
  cluster,
  namespaceOptions,
  knownWorkspaceFiles,
  onClientCommand,
  queuedError,
  onRetryQueued,
  onDismissQueued,
  autoFocusNonce,
  popoverSide = 'top',
}: ZhiweiComposerProps) {
  const auth = useOptionalAuth()
  const message = useMessage()
  const userId = auth?.me?.user?.id || auth?.me?.user?.username || undefined
  const draftId = sessionId || NEW_SESSION_ID
  const value = useZhiweiStore((s) => s.draftsById[draftId] ?? '')
  const setDraft = useZhiweiStore((s) => s.setSessionDraftInput)
  const latestTurnId = useZhiweiStore((s) => {
    if (!sessionId) return null
    const rt = s.sessionsById[sessionId]
    if (!rt) return null
    const lastAssistant = rt.messages.findLast((m) => m.role === 'assistant')
    if (lastAssistant) {
      if (lastAssistant.error || lastAssistant.interruption === 'stopped') return null
      return lastAssistant.turnId ?? null
    }
    return rt.lastClosedTurnId ?? null
  })
  const suggestionEntry = useZhiweiPromptSuggestions((s) =>
    sessionId ? s.bySession[sessionId] : undefined,
  )
  const dismissTurn = useZhiweiPromptSuggestions((s) => s.dismissTurn)
  const activeSuggestion =
    !streaming &&
    !readOnly &&
    hasMessages &&
    providers.length > 0 &&
    suggestionEntry &&
    latestTurnId &&
    suggestionEntry.turn_id === latestTurnId
      ? suggestionEntry.suggestion
      : null
  const staged = useStagedSteerQueue({ sessionId: draftId, readOnly, userId })
  const isShellDirectDraft = allowPlatformShell && value.trimStart().startsWith('!')
  const lockedReadOnly = hasWriteTools === false && !allowPlatformShell
  const slashMenuNode = (
    <SlashCommandMenu
      sessionId={sessionId}
      value={isShellDirectDraft ? '' : value}
      readOnly={readOnly}
      className={popoverSide === 'bottom' ? 'mb-1.5' : 'mt-1.5'}
      onPickCommand={(cmdName) => setDraft(draftId, `/${cmdName} `)}
      onClearDraft={() => setDraft(draftId, '')}
    />
  )
  const activeProvider = providers.find((p) => p.id === providerId)
  const activeModel = (activeProvider?.models ?? []).find((m) => m.id === modelId)
  const effortLevels: Effort[] =
    activeModel?.effort_levels && activeModel.effort_levels.length > 0
      ? activeModel.effort_levels
      : EFFORTS

  return (
    <div className="w-full">
      {popoverSide === 'bottom' && slashMenuNode}
      <SteerQueueDock
        key={JSON.stringify([userId, draftId])}
        stagedItems={staged.items}
        steerQueue={steerQueue}
        followUpQueue={followUpQueue}
        disabled={Boolean(readOnly || providersLoading)}
        onEditStaged={staged.updateText}
        onMoveStaged={staged.move}
        onRemoveStaged={staged.remove}
        onPromoteStaged={streaming && canSendTurnControl(turnId) && onSteer && !uploading
          ? (item) => {
              void staged.promoteToSteer(item.id, (text) => onSteer(text, 'steer', 'staged'))
                .catch(() => message.error('插话失败，指令已保留在暂存队列'))
            }
          : undefined}
        onCopyToDraft={(text) => setDraft(draftId, value ? `${value}\n${text}` : text)}
      />
      <ChatComposer
        value={value}
        onChange={(text) => setDraft(draftId, text)}
        onSubmit={onSubmit}
        onSteer={onSteer}
        onStage={(text) => {
          const entry = staged.enqueue(text)
          if (entry) setDraft(draftId, '')
        }}
        loading={streaming}
        promptSuggestion={activeSuggestion}
        onAcceptSuggestion={
          sessionId && suggestionEntry && activeSuggestion
            ? () => dismissTurn(sessionId, suggestionEntry.turn_id)
            : undefined
        }
        onDismissSuggestion={
          sessionId && suggestionEntry && activeSuggestion
            ? () => dismissTurn(sessionId, suggestionEntry.turn_id)
            : undefined
        }
        canControlTurn={streaming ? canSendTurnControl(turnId) : true}
        disabled={providersLoading || readOnly}
        readOnly={readOnly}
        onCancel={onCancel}
        effort={effort}
        effortPulseNonce={effortPulseNonce}
        popoverSide={popoverSide}
        placeholder={
          readOnly
            ? '该会话为旧版引擎历史记录（只读），草稿已保留，请新建对话继续'
            : streaming
              ? onSteer
                ? '正在执行诊断… 可输入后点击「插话纠偏」或「排队追问」'
                : '正在执行诊断…'
              : !providersLoading && providers.length === 0
                ? allowPlatformShell
                  ? '尚未绑定可用模型，可输入 ! <命令> 直连执行工作区终端命令'
                  : '尚未绑定可用模型，请先配置或联系管理员分配模型'
                : hasMessages && providers.length > 0
                  ? allowPlatformShell
                    ? '继续追问，或键入 / @ # !'
                    : '继续追问，或键入 / @ #'
                  : allowPlatformShell
                    ? '输入排障问题，键入 / 唤起技能，@ 引用资源，或以 ! 执行终端命令'
                    : '输入排障问题，键入 / 唤起技能，或 @ 引用资源'
        }
        attachments={attachments}
        uploading={uploading}
        sessionId={sessionId}
        cluster={cluster}
        namespaceOptions={namespaceOptions}
        knownWorkspaceFiles={knownWorkspaceFiles}
        permissionMode={permissionMode}
        allowPlatformShell={allowPlatformShell}
        autoFocusNonce={autoFocusNonce}
        onClientCommand={onClientCommand}
        onChangePermissionMode={onChangePermissionMode}
        queuedError={queuedError}
        onRetryQueued={onRetryQueued}
        onDismissQueued={onDismissQueued}
        onAddFiles={onAddFiles}
        onRemoveAttachment={onRemoveAttachment}
        footer={
          <div className="cds-composer-toolbar">
            <div className="cds-composer-footer-controls">
              <ZhiweiModelPicker
                placement={popoverSide === 'bottom' ? 'bottomLeft' : 'topLeft'}
                enableHotkey
                providers={providers}
                providerId={providerId}
                modelId={modelId}
                effort={effort}
                locked={modelLocked}
                onUnlockModelSwitch={onUnlockModelSwitch}
                disabled={readOnly || streaming || providersLoading || providers.length === 0}
                externalOpen={modelPickerOpen}
                onExternalOpenChange={onModelPickerOpenChange}
                onPickModel={onPickModel}
              />
              <EffortQuickSwitcher
                effort={effort}
                levels={effortLevels}
                disabled={readOnly || streaming || providersLoading || providers.length === 0 || !modelId}
                providerId={providerId}
                modelId={modelId}
                onChange={onPickEffort}
                side={popoverSide}
              />
              <span className="flex-1 min-w-1" />
              <ContextUsageBadge
                usageMetrics={usageMetrics}
                contextWindowLimit={activeModel?.context_window}
                side={popoverSide}
                onNewSession={onClientCommand ? () => onClientCommand('new') : undefined}
              />
              <AiCapabilityScopeBadge
                roleSummary={effectiveRoleSummary}
                cluster={cluster}
                authorizedNamespaces={authorizedNamespaces}
                allNamespaces={allNamespaces}
                hasWriteTools={hasWriteTools}
                allowPlatformShell={allowPlatformShell}
                hostExecPolicy={hostExecPolicy}
                hostExecTier0Policy={hostExecTier0Policy}
                side={popoverSide}
              />
              <PermissionPicker
                value={permissionMode}
                canBypassPermissions={canBypassPermissions}
                allowedModes={allowedPermissionModes}
                lockedReadOnly={lockedReadOnly}
                onChange={onChangePermissionMode}
                side={popoverSide}
              />
            </div>
          </div>
        }
      />
      {popoverSide !== 'bottom' && slashMenuNode}
    </div>
  )
}
