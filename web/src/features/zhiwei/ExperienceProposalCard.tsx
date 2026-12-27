import { useState } from 'react'
import { BookOpen, CheckCircle2, Edit3, ShieldAlert, Sparkles } from 'lucide-react'
import { publishTroubleshootingExperience } from '../../api/ai'
import type { TroubleshootingExperience } from '../../api/ai'
import { ApiError } from '../../api/client'
import { useOptionalAuth } from '../../context/AuthContext'
import { isReadonly } from '../../api/auth'
import { isExperienceAdmin } from './settings/quotaUtils'
import { ZwBadge, ZwButton, ZwCard } from './ui/primitives'

interface ExperienceProposalCardProps {
  experience: TroubleshootingExperience
  onPublished?: (updated: TroubleshootingExperience) => void
  onEditInMemory?: () => void
  onError?: (message: string) => void
}

export function ExperienceProposalCard({
  experience,
  onPublished,
  onEditInMemory,
  onError,
}: ExperienceProposalCardProps) {
  const auth = useOptionalAuth()
  const canPublish = auth?.me
    ? isExperienceAdmin(auth.me.platform_permissions, auth.isSuperAdmin)
    : !isReadonly()
  const [publishing, setPublishing] = useState(false)
  const [localStatus, setLocalStatus] = useState(experience.status)
  const [outdatedRevision, setOutdatedRevision] = useState<number>()

  const effectiveStatus = experience.status === 'draft' ? localStatus : experience.status
  const isDraft = effectiveStatus === 'draft'
  const isPublished = effectiveStatus === 'published'
  const isQuarantined = effectiveStatus === 'quarantined'
  const revision = experience.revision
  const needsLatest = !revision || outdatedRevision === revision

  const handlePublish = async () => {
    if (!canPublish || !isDraft || publishing || !revision || needsLatest) return
    setPublishing(true)
    try {
      const updated = await publishTroubleshootingExperience(experience.id, revision)
      setLocalStatus(updated.status)
      onPublished?.(updated)
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        setOutdatedRevision(revision)
        onError?.('经验已变更，请在经验库中查看最新版本')
      } else {
        onError?.((e as Error).message || '发布经验失败')
      }
    } finally {
      setPublishing(false)
    }
  }

  return (
    <ZwCard
      data-cds="ExperienceProposalCard"
      className="my-2 px-4 py-3 border-l-[3px] border-l-[var(--cds-clay)]"
    >
      <div className="flex items-start justify-between gap-3 flex-wrap">
        <div className="flex items-center gap-2 min-w-0">
          <Sparkles size={15} className="text-[var(--cds-clay)] shrink-0" aria-hidden="true" />
          <span className="text-body font-semibold text-[var(--cds-text-primary)] truncate">
            {experience.title}
          </span>
          <ZwBadge tone={isPublished ? 'success' : isDraft ? 'warning' : isQuarantined ? 'error' : 'neutral'}>
            {isPublished ? '已发布全局库' : isDraft ? '候选经验草稿' : isQuarantined ? '已隔离' : '已废弃'}
          </ZwBadge>
          {experience.category && <ZwBadge tone="neutral">{experience.category}</ZwBadge>}
          {experience.cluster_scope && <ZwBadge tone="interact">{experience.cluster_scope}</ZwBadge>}
        </div>

        <div className="flex items-center gap-2 shrink-0">
          {isDraft && (
            canPublish && !needsLatest ? (
              <ZwButton
                variant="brand"
                size="xs"
                loading={publishing}
                onClick={() => void handlePublish()}
              >
                <CheckCircle2 size={13} aria-hidden="true" />
                <span>确认发布到全局经验库</span>
              </ZwButton>
            ) : (
              <span className="text-caption text-[var(--cds-text-tertiary)]">
                {canPublish && needsLatest ? '请在经验库中查看最新版本' : '待平台管理员审核发布'}
              </span>
            )
          )}
          {isPublished && (
            <span className="inline-flex items-center gap-1 text-caption text-[var(--cds-success)]">
              <CheckCircle2 size={13} aria-hidden="true" />
              <span>已纳入全局检索</span>
            </span>
          )}
          {onEditInMemory && (
            <ZwButton variant="ghost" size="xs" onClick={onEditInMemory}>
              <Edit3 size={12} aria-hidden="true" />
              <span>{needsLatest ? '打开经验库' : '在记忆与经验中编辑'}</span>
            </ZwButton>
          )}
        </div>
      </div>

      {isQuarantined && experience.quarantine_reason && (
        <div
          role="alert"
          className="mt-2 flex items-start gap-2 rounded-cds-sm bg-[var(--cds-tint-error)] px-3 py-2 text-footnote text-[var(--cds-error)]"
        >
          <ShieldAlert size={14} aria-hidden="true" className="shrink-0 mt-0.5" />
          <span>隔离原因：{experience.quarantine_reason}</span>
        </div>
      )}

      <div className="mt-2.5 grid grid-cols-1 gap-2 text-footnote">
        {experience.symptoms && (
          <div className="rounded-cds-sm bg-[var(--cds-surface-3)] px-3 py-2">
            <div className="text-caption font-medium text-[var(--cds-text-tertiary)] mb-0.5">故障现象</div>
            <div className="text-[var(--cds-text-primary)] whitespace-pre-wrap">{experience.symptoms}</div>
          </div>
        )}
        {experience.root_cause && (
          <div className="rounded-cds-sm bg-[var(--cds-surface-3)] px-3 py-2">
            <div className="text-caption font-medium text-[var(--cds-text-tertiary)] mb-0.5">根因分析</div>
            <div className="text-[var(--cds-text-primary)] whitespace-pre-wrap">{experience.root_cause}</div>
          </div>
        )}
        {experience.resolution && (
          <div className="rounded-cds-sm bg-[var(--cds-surface-3)] px-3 py-2">
            <div className="text-caption font-medium text-[var(--cds-text-tertiary)] mb-0.5 flex items-center gap-1">
              <BookOpen size={11} aria-hidden="true" />
              <span>处置解法</span>
            </div>
            <div className="text-[var(--cds-text-primary)] whitespace-pre-wrap">{experience.resolution}</div>
          </div>
        )}
      </div>
    </ZwCard>
  )
}
