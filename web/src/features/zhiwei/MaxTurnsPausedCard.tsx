import { FastForward, FileText, PauseCircle } from 'lucide-react'
import type { MaxTurnsPausedState } from '../../stores/useZhiweiStore'
import { ZwBadge, ZwButton, ZwCard } from './ui/primitives'

interface MaxTurnsPausedCardProps {
  state: MaxTurnsPausedState
  disabled?: boolean
  onContinueMaxTurns: () => void
  onSummarizeNow: () => void
}

export function MaxTurnsPausedCard({
  state,
  disabled,
  onContinueMaxTurns,
  onSummarizeNow,
}: MaxTurnsPausedCardProps) {
  if (!state.paused) return null

  const usedTurns = state.current_turns ?? state.max_turns ?? 150
  const maxTurns = state.max_turns ?? usedTurns

  return (
    <ZwCard
      data-cds="MaxTurnsPausedCard"
      className="my-2 px-4 py-3 border-l-[3px] border-l-[var(--cds-warning)]"
    >
      <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex items-start gap-2.5 min-w-0">
          <PauseCircle
            size={18}
            className="text-[var(--cds-warning)] shrink-0 mt-0.5"
            aria-hidden="true"
          />
          <div className="min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <span className="text-body font-semibold text-[var(--cds-text-primary)]">
                已达单轮排查步数上限，现场上下文已保留
              </span>
              <ZwBadge tone="warning" className="tabular-nums">
                {usedTurns} / {maxTurns} 步
              </ZwBadge>
            </div>
            <p className="m-0 mt-1 text-footnote text-[var(--cds-text-secondary)]">
              {state.message || '为防止长链路无限循环消耗额度，当前会话已安全暂停。您可以追加预算继续深挖，或基于现有证据立即汇总结论。'}
            </p>
          </div>
        </div>

        <div className="flex items-center gap-2 shrink-0 flex-wrap">
          {state.can_resume !== false && (
            <ZwButton
              variant="tinted"
              size="sm"
              disabled={disabled}
              onClick={onContinueMaxTurns}
            >
              <FastForward size={13} aria-hidden="true" />
              <span>继续排查 +50 步</span>
            </ZwButton>
          )}
          <ZwButton
            variant="secondary"
            size="sm"
            disabled={disabled}
            onClick={onSummarizeNow}
          >
            <FileText size={13} aria-hidden="true" />
            <span>立刻基于已有线索汇总结论</span>
          </ZwButton>
        </div>
      </div>
    </ZwCard>
  )
}
