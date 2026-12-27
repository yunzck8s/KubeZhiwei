// ChatComposer 顶部区：发送失败暂存横幅、SHELL 终端模式提示、附件 / 技能 / 引用胶囊（R4-AI-C 从 ChatComposer.tsx 原样搬出）
import { CdsButton } from '../ui'
import { AttachmentChips } from './AttachmentChips'
import type { PendingAttachment, SelectedMentionChip, SelectedSkillChip } from './AttachmentChips'
import type { QueuedFailedMessage } from './composerModel'

interface ComposerHeaderProps {
  value: string
  onChange: (v: string) => void
  steerQueue?: string[]
  followUpQueue?: string[]
  queuedError?: QueuedFailedMessage | null
  onRetryQueued?: () => void
  onDismissQueued?: () => void
  isShellMode: boolean
  hasChips: boolean
  attachments: PendingAttachment[]
  uploading: boolean
  onRemoveAttachment?: (key: string) => void
  selectedSkills: SelectedSkillChip[]
  onRemoveSkill: (name: string) => void
  selectedMentions: SelectedMentionChip[]
  onRemoveMention: (key: string) => void
}

export function ComposerHeader({
  value,
  onChange,
  steerQueue = [],
  followUpQueue = [],
  queuedError,
  onRetryQueued,
  onDismissQueued,
  isShellMode,
  hasChips,
  attachments,
  uploading,
  onRemoveAttachment,
  selectedSkills,
  onRemoveSkill,
  selectedMentions,
  onRemoveMention,
}: ComposerHeaderProps) {
  const hasPendingQueues = steerQueue.length > 0 || followUpQueue.length > 0
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
      {hasPendingQueues && (
        <div className="zw-queue-bar" data-cds="ComposerPendingQueues" role="status" aria-live="polite">
          {steerQueue.map((item, idx) => (
            <span key={`steer-${idx}`} className="zw-queue-chip" data-mode="steer" title={item}>
              <span className="zw-queue-chip-tag">插话</span>
              <span className="zw-queue-chip-text">{item}</span>
            </span>
          ))}
          {followUpQueue.map((item, idx) => (
            <span key={`follow-${idx}`} className="zw-queue-chip" data-mode="follow_up" title={item}>
              <span className="zw-queue-chip-tag">排队</span>
              <span className="zw-queue-chip-text">{item}</span>
            </span>
          ))}
          <span className="zw-queue-count tabular-nums">
            {steerQueue.length + followUpQueue.length} 条待处理
          </span>
        </div>
      )}

      {queuedError && (
        <div
          data-cds="ChatComposerQueuedMessages"
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            flexWrap: 'wrap',
            gap: 8,
            padding: '7px 10px',
            borderRadius: 8,
            background: 'var(--cds-tint-warning)',
            color: 'var(--cds-warning)',
            fontSize: 12,
          }}
        >
          <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1, minWidth: 160 }}>
            发送未完成：{queuedError.error}
          </span>
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
            <CdsButton
              size="xs"
              variant="secondary"
              style={{ fontSize: 12 }}
              onClick={() => {
                onChange(queuedError.text)
                onDismissQueued?.()
              }}
            >
              恢复编辑
            </CdsButton>
            {onRetryQueued && (
              <CdsButton
                size="xs"
                variant="primary"
                style={{ fontSize: 12, boxShadow: 'none' }}
                onClick={onRetryQueued}
              >
                一键重试
              </CdsButton>
            )}
          </div>
        </div>
      )}

      {isShellMode && (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 8,
            padding: '5px 10px',
            borderRadius: 7,
            background: 'var(--cds-surface-3)',
            fontSize: 12,
            color: 'var(--cds-text-secondary)',
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 7, minWidth: 0 }}>
            <span
              style={{
                fontSize: 11,
                fontWeight: 600,
                padding: '1px 6px',
                borderRadius: 4,
                background: 'var(--cds-alpha-2)',
                color: 'var(--cds-text-primary)',
                flexShrink: 0,
              }}
            >
              SHELL
            </span>
            <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
              工作区直连执行（0 Token），输出自动注入后续诊断上下文
            </span>
          </div>
          <button
            type="button"
            onClick={() => onChange(value.replace(/^\s*!\s*/, ''))}
            style={{
              border: 'none',
              background: 'transparent',
              color: 'var(--cds-text-tertiary)',
              fontSize: 12,
              cursor: 'pointer',
              padding: 0,
              flexShrink: 0,
            }}
          >
            退出终端模式
          </button>
        </div>
      )}

      {hasChips && (
        <AttachmentChips
          items={attachments}
          uploading={uploading}
          onRemove={(k) => onRemoveAttachment?.(k)}
          skills={selectedSkills}
          onRemoveSkill={onRemoveSkill}
          mentions={selectedMentions}
          onRemoveMention={onRemoveMention}
        />
      )}
    </div>
  )
}
