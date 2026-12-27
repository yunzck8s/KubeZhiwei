// 知微台「当前 AI 权限范围」紧凑可检视徽章与浮层（AiCapabilityScopeBadge）· CDS 4.0
import { ShieldCheck } from 'lucide-react'
import { Badge } from '../ui/badge'
import { Popover, PopoverContent, PopoverTrigger } from '../ui/popover'

export interface AiCapabilityScopeBadgeProps {
  roleSummary?: string
  cluster?: string
  authorizedNamespaces?: string[]
  allNamespaces?: boolean
  hasWriteTools?: boolean
  allowPlatformShell?: boolean
  hostExecPolicy?: string
  hostExecTier0Policy?: string
  side?: 'top' | 'bottom'
}

const HOST_EXEC_POLICY_LABEL: Record<string, string> = {
  none: '未授权',
  readonly: 'Tier 0 只读诊断',
  operate: 'Tier 0/1/2 受控执行',
}

const TIER0_POLICY_LABEL: Record<string, string> = {
  auto_approve: '自动放行',
  session_once: '本会话确认一次',
  always_ask: '每次确认',
}

export function AiCapabilityScopeBadge({
  roleSummary,
  cluster,
  authorizedNamespaces,
  allNamespaces,
  hasWriteTools,
  allowPlatformShell,
  hostExecPolicy,
  hostExecTier0Policy,
  side = 'top',
}: AiCapabilityScopeBadgeProps) {
  const summaryText = roleSummary?.trim() || (hasWriteTools ? '读写排查' : '只读排查')
  const isReadOnly = hasWriteTools === false && !allowPlatformShell
  const hostPolicyText = hostExecPolicy
    ? HOST_EXEC_POLICY_LABEL[hostExecPolicy] ?? hostExecPolicy
    : '未授权'
  const tier0Text = hostExecTier0Policy
    ? TIER0_POLICY_LABEL[hostExecTier0Policy] ?? hostExecTier0Policy
    : undefined

  return (
    <Popover>
      <PopoverTrigger
        render={
          <button
            type="button"
            data-cds="AiCapabilityScopeBadge"
            className="inline-flex h-[24px] max-w-[160px] shrink-0 items-center gap-1 rounded-[var(--cds-radius)] border-0 bg-[var(--cds-surface-3)] px-2 text-caption font-medium text-[var(--cds-text-secondary)] transition-colors hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)] cursor-pointer"
            aria-label={`当前 AI 权限范围：${summaryText}`}
          >
            <ShieldCheck size={12} className="shrink-0 text-[var(--cds-interact-text)]" aria-hidden="true" />
            <span className="truncate">{summaryText}</span>
          </button>
        }
      />
      <PopoverContent side={side} align="end" className="w-[290px] p-3">
        <div className="flex flex-col gap-2.5 text-footnote">
          <div className="flex items-center justify-between gap-2">
            <span className="font-semibold text-[var(--cds-text-primary)]">当前 AI 权限范围</span>
            <Badge size="sm" tone={isReadOnly ? 'neutral' : 'interact'}>
              {isReadOnly ? '只读上限' : allowPlatformShell ? '全权限超管' : '受控读写'}
            </Badge>
          </div>

          <div className="flex flex-col gap-1.5 rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] p-2.5 text-caption">
            <div className="flex items-start justify-between gap-2">
              <span className="shrink-0 text-[var(--cds-text-tertiary)]">有效角色</span>
              <span className="text-right font-medium text-[var(--cds-text-primary)]">{summaryText}</span>
            </div>

            <div className="flex items-start justify-between gap-2">
              <span className="shrink-0 text-[var(--cds-text-tertiary)]">当前集群</span>
              <span
                className="text-right text-[var(--cds-text-primary)] tabular-nums"
                style={{ fontFamily: 'var(--font-anthropic-mono)' }}
              >
                {cluster?.trim() || '全部已授权'}
              </span>
            </div>

            <div className="flex items-start justify-between gap-2">
              <span className="shrink-0 text-[var(--cds-text-tertiary)]">授权命名空间</span>
              <span className="text-right text-[var(--cds-text-primary)]">
                {authorizedNamespaces && authorizedNamespaces.length > 0
                  ? authorizedNamespaces.length > 4
                    ? `${authorizedNamespaces.slice(0, 4).join(', ')} 等 ${authorizedNamespaces.length} 个`
                    : authorizedNamespaces.join(', ')
                  : allNamespaces === false
                    ? '无命名空间授权'
                    : '全部授权范围'}
              </span>
            </div>

            <div className="flex items-start justify-between gap-2">
              <span className="shrink-0 text-[var(--cds-text-tertiary)]">主机命令</span>
              <span className="text-right text-[var(--cds-text-primary)]">
                {hostPolicyText}
                {tier0Text && hostExecPolicy && hostExecPolicy !== 'none' ? ` · Tier 0 ${tier0Text}` : ''}
              </span>
            </div>

            <div className="flex items-start justify-between gap-2">
              <span className="shrink-0 text-[var(--cds-text-tertiary)]">平台 Shell</span>
              <span className="text-right text-[var(--cds-text-primary)]">
                {allowPlatformShell ? '已启用 (! 直通与 Bash)' : '已禁用'}
              </span>
            </div>
          </div>

          <div className="text-caption leading-relaxed text-[var(--cds-text-tertiary)]">
            实际工具调用由 Go 控制面按实时 IAM 权限与审批票据 Fail-Closed 复核。
          </div>
        </div>
      </PopoverContent>
    </Popover>
  )
}
