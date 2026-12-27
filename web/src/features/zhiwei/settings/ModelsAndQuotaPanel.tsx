import { useCallback, useEffect, useMemo, useState } from 'react'
import type { ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  BarChart3,
  Boxes,
  Gauge,
  KeyRound,
  Link2,
  Pencil,
  Plus,
  RefreshCw,
  Share2,
  Trash2,
  Users,
} from 'lucide-react'
import { deleteAiProvider, listAiProviders, updateAiProvider } from '../../../api/ai'
import type { AiProvider, AiTemplate, QuotaMode, UserQuotaStatus } from '../../../api/ai'
import { ProviderLogo } from '../../../components/ai/ProviderLogo'
import { isReadonly } from '../../../api/auth'
import { useOptionalAuth } from '../../../context/AuthContext'
import { EmptyState, ErrorState, Mono, SegmentedControl, useCdsConfirm } from '../../../components/ui'
import { Switch } from '../../../components/ui/switch'
import { useMessage } from '../../../components/ui/use-message'
import { formatContextWindow, formatProviderBadgeLabel } from '../../../lib/providerTemplates'
import { ProviderModal } from '../../../views/ai-settings/ProviderModal'
import {
  ZwBadge,
  ZwButton,
  ZwQuotaBar,
  ZwSkeleton,
} from '../ui/primitives'
import { ShareQuotaModal } from './ShareQuotaModal'
import { SubagentPreferenceCard } from './SubagentPreferenceCard'
import {
  formatQuotaDenyReason,
  formatQuotaModeLabel,
  formatQuotaPeriodLabel,
  formatQuotaResetText,
  formatQuotaValue,
  formatShareModeLabel,
  isPlatformPolicyAdmin,
  normalizeProviderQuotaStatus,
  normalizeShareMode,
  redactProviderSecretsForViewer,
} from './quotaUtils'
import {
  countAvailableModels,
  countQuotaConstrainedProviders,
  isProviderQuotaConstrained,
} from '../workbenchModel'

type ProviderGroupTab = 'mine' | 'shared' | 'platform'

export interface ModelsAndQuotaPanelProps {
  onProvidersChanged?: () => void
}

function QuotaStatusBlock({ quota, ownerScope }: { quota: UserQuotaStatus | null; ownerScope?: string | null }) {
  if (!quota) {
    return (
      <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3 py-2 text-caption text-ink-tertiary">
        当前未配置独立限额（按共享池或平台默认规则计费）
      </div>
    )
  }

  const unit =
    quota.quota_mode === 'cost'
      ? (quota.currency ?? 'CNY')
      : quota.quota_mode === 'weighted_tokens'
        ? 'wt'
        : quota.quota_mode === 'turns'
          ? '轮'
          : ''
  const hasPool = quota.pool_limit !== undefined && quota.pool_limit > 0
  const poolMode = ((quota.pool_quota_mode as QuotaMode | undefined) || quota.quota_mode) as QuotaMode
  const poolUnit =
    poolMode === 'cost'
      ? (quota.currency ?? 'CNY')
      : poolMode === 'weighted_tokens'
        ? 'wt'
        : poolMode === 'turns'
          ? '轮'
          : ''

  return (
    <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-2.5 flex flex-col gap-2">
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-1.5 flex-wrap">
          {quota.quota_mode === 'unlimited' && hasPool ? (
            <ZwBadge tone={quota.allowed ? 'interact' : 'error'}>受共享总池约束</ZwBadge>
          ) : (
            <ZwBadge tone={quota.allowed ? 'interact' : 'error'}>
              {formatQuotaModeLabel(quota.quota_mode)}
            </ZwBadge>
          )}
          <ZwBadge tone="neutral">{formatQuotaPeriodLabel(quota.period)}</ZwBadge>
          {!quota.allowed && (
            <ZwBadge tone="error">{formatQuotaDenyReason(quota.reason, ownerScope) || '额度已达上限'}</ZwBadge>
          )}
        </div>
        <span className="text-caption text-ink-tertiary tabular-nums">
          {formatQuotaResetText(quota.period, quota.reset_at)}
        </span>
      </div>

      {quota.quota_mode !== 'unlimited' && quota.limit > 0 ? (
        <ZwQuotaBar
          label="我的周期用量"
          used={Number(quota.used.toFixed(quota.quota_mode === 'cost' ? 4 : 0))}
          limit={quota.limit}
          unit={unit}
          extra={
            <span className="text-caption text-ink-secondary">
              剩余 {formatQuotaValue(quota.quota_mode, quota.remaining, quota.currency)}
            </span>
          }
        />
      ) : (
        <div className="text-caption text-ink-secondary tabular-nums">
          {hasPool
            ? '未设个人单人上限 · 实时受共享总池额度约束'
            : `本周期已用：${formatQuotaValue(quota.quota_mode, quota.used, quota.currency)} · 额度无上限`}
        </div>
      )}

      {hasPool && (
        <ZwQuotaBar
          label="共享总池"
          used={Number((quota.pool_used ?? 0).toFixed(poolMode === 'cost' ? 4 : 0))}
          limit={quota.pool_limit ?? 0}
          unit={poolUnit}
        />
      )}
    </div>
  )
}

function StatTile({ icon, label, value }: { icon: ReactNode; label: string; value: ReactNode }) {
  return (
    <div className="zw-stat-tile">
      <span className="zw-stat-tile-icon" aria-hidden="true">
        {icon}
      </span>
      <div className="flex flex-col min-w-0">
        <span className="text-heading font-semibold text-[var(--cds-text-primary)] tabular-nums leading-tight">
          {value}
        </span>
        <span className="text-caption text-[var(--cds-text-tertiary)] truncate">{label}</span>
      </div>
    </div>
  )
}

function IconAction({
  label,
  onClick,
  danger,
  children,
}: {
  label: string
  onClick: () => void
  danger?: boolean
  children: ReactNode
}) {
  return (
    <button
      type="button"
      className="zw-icon-action"
      data-danger={danger ? 'true' : undefined}
      aria-label={label}
      title={label}
      onClick={onClick}
    >
      {children}
    </button>
  )
}

function ProviderCard({
  provider: p,
  templates,
  variant,
  toggling,
  onToggle,
  onShare,
  onAnalytics,
  onEdit,
  onRemove,
}: {
  provider: AiProvider
  templates: AiTemplate[]
  variant: ProviderGroupTab
  toggling: boolean
  onToggle: () => void
  onShare: () => void
  onAnalytics: () => void
  onEdit: () => void
  onRemove: () => void
}) {
  const quota = normalizeProviderQuotaStatus(p)
  const models = p.models ?? []
  const isMine = variant === 'mine'
  const shareMode = normalizeShareMode(p.share_mode, 'personal')
  const showQuota = isMine ? isProviderQuotaConstrained(p) : true

  return (
    <article className="zw-glass-card zw-provider-card" data-disabled={p.enabled === false ? 'true' : undefined}>
      <header className="flex items-start gap-3">
        <span className="zw-provider-logo">
          <ProviderLogo provider={p} size={22} />
        </span>
        <div className="flex flex-col gap-1 min-w-0 flex-1">
          <div className="flex items-center gap-2 min-w-0">
            <h3 className="m-0 text-body font-semibold text-[var(--cds-text-primary)] truncate">{p.name}</h3>
            {p.enabled === false && <ZwBadge tone="warning">已停用</ZwBadge>}
          </div>
          <div className="flex items-center gap-1.5 flex-wrap">
            <ZwBadge tone="neutral">{formatProviderBadgeLabel(p.template, templates)}</ZwBadge>
            {isMine && (
              <ZwBadge tone={shareMode === 'private' ? 'neutral' : 'interact'}>
                <Users size={12} aria-hidden="true" />
                {formatShareModeLabel(p.share_mode, 'personal')}
              </ZwBadge>
            )}
            {variant === 'shared' && <ZwBadge tone="interact">来自 {p.owner_name || '团队成员'}</ZwBadge>}
            {variant === 'platform' && <ZwBadge tone="info">平台提供 · 只读</ZwBadge>}
          </div>
        </div>
        {isMine && (
          <div className="flex items-center gap-1.5 shrink-0">
            <span className="text-caption text-[var(--cds-text-tertiary)]" aria-hidden="true">
              {p.enabled ? '启用' : '停用'}
            </span>
            <Switch
              size="sm"
              checked={p.enabled}
              disabled={toggling}
              loading={toggling}
              onCheckedChange={() => onToggle()}
              aria-label={`${p.name} 启用状态`}
            />
          </div>
        )}
      </header>

      {isMine && (
        <div className="flex items-center gap-1.5 text-caption text-[var(--cds-text-tertiary)] min-w-0">
          <Link2 size={12} aria-hidden="true" className="shrink-0" />
          <span className="truncate min-w-0"><Mono>{p.base_url || '—'}</Mono></span>
          <span aria-hidden="true">·</span>
          <KeyRound size={12} aria-hidden="true" className="shrink-0" />
          <span className="shrink-0 max-w-[140px] truncate"><Mono>{p.api_key || '—'}</Mono></span>
        </div>
      )}

      <div className="flex flex-col gap-2">
        <span className="text-caption text-[var(--cds-text-muted)] tabular-nums">{models.length} 个模型</span>
        {models.length > 0 ? (
          <ul className="list-none m-0 p-0 flex flex-wrap gap-1.5">
            {models.map((m) => (
              <li key={m.id} className="zw-model-chip">
                <span className="truncate">{m.label || m.id}</span>
                {m.context_window > 0 && (
                  <span className="zw-model-chip-ctx">{formatContextWindow(m.context_window)}</span>
                )}
              </li>
            ))}
          </ul>
        ) : (
          <span className="text-caption text-[var(--cds-text-muted)]">尚未拉取模型</span>
        )}
      </div>

      {showQuota && <QuotaStatusBlock quota={quota} ownerScope={p.owner_scope || (variant === 'platform' ? 'platform' : undefined)} />}

      {isMine && (
        <footer className="zw-provider-actions">
          <ZwButton variant="tinted" size="xs" onClick={onShare}>
            <Share2 size={14} aria-hidden="true" />
            共享与配额
          </ZwButton>
          <div className="flex items-center gap-1 ml-auto">
            <IconAction label="用量统计" onClick={onAnalytics}>
              <BarChart3 size={14} aria-hidden="true" />
            </IconAction>
            <IconAction label="编辑 / 拉取模型" onClick={onEdit}>
              <Pencil size={14} aria-hidden="true" />
            </IconAction>
            <IconAction label="删除供应商" onClick={onRemove} danger>
              <Trash2 size={14} aria-hidden="true" />
            </IconAction>
          </div>
        </footer>
      )}
    </article>
  )
}

export function ModelsAndQuotaPanel({ onProvidersChanged }: ModelsAndQuotaPanelProps) {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const navigate = useNavigate()
  const auth = useOptionalAuth()
  const canManagePlatform = auth?.me
    ? isPlatformPolicyAdmin(auth.me.platform_permissions, auth.isSuperAdmin)
    : !isReadonly()

  const [tab, setTab] = useState<ProviderGroupTab>('mine')
  const [providers, setProviders] = useState<AiProvider[] | null>(null)
  const [templates, setTemplates] = useState<AiTemplate[]>([])
  const [loadError, setLoadError] = useState<string | null>(null)
  const [refreshing, setRefreshing] = useState(false)
  const [togglingId, setTogglingId] = useState<string | null>(null)

  const [reloadTick, setReloadTick] = useState(0)
  const [providerModal, setProviderModal] = useState<{ editing?: AiProvider } | null>(null)
  const [shareModal, setShareModal] = useState<{ provider: AiProvider; tab: 'sharing' | 'analytics' } | null>(null)

  const triggerReload = useCallback(
    (notifyParent = false) => {
      setRefreshing(true)
      setLoadError(null)
      setReloadTick((t) => t + 1)
      if (notifyParent) onProvidersChanged?.()
    },
    [onProvidersChanged],
  )

  useEffect(() => {
    let alive = true
    listAiProviders({ include_platform: true, view: 'chat' })
      .then((res) => {
        if (!alive) return
        setProviders(res.providers ?? [])
        setTemplates(res.templates ?? [])
        setLoadError(null)
        setRefreshing(false)
      })
      .catch((e: Error) => {
        if (!alive) return
        setLoadError(e.message)
        setRefreshing(false)
      })
    return () => {
      alive = false
    }
  }, [reloadTick])

  const { mineProviders, sharedProviders, platformProviders } = useMemo(() => {
    const mine: AiProvider[] = []
    const shared: AiProvider[] = []
    const platform: AiProvider[] = []
    for (const p of providers ?? []) {
      if (p.ownership === 'mine' || (p.owner_scope === 'personal' && p.ownership !== 'shared')) {
        mine.push(p)
      } else if (p.ownership === 'shared') {
        shared.push(redactProviderSecretsForViewer(p))
      } else {
        platform.push(redactProviderSecretsForViewer(p))
      }
    }
    return { mineProviders: mine, sharedProviders: shared, platformProviders: platform }
  }, [providers])

  const toggleEnabled = async (p: AiProvider) => {
    if (togglingId) return
    setTogglingId(p.id)
    try {
      await updateAiProvider(p.id, { ...p, enabled: !p.enabled, api_key: '' })
      setProviders((prev) => prev?.map((x) => (x.id === p.id ? { ...x, enabled: !p.enabled } : x)) ?? prev)
      triggerReload(true)
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setTogglingId(null)
    }
  }

  const removeProvider = (p: AiProvider) => {
    confirm({
      title: `删除个人供应商「${p.name}」？`,
      description: '删除后，您自己及已受邀使用该供应商的成员将无法继续通过它发起对话。',
      confirmLabel: '删除',
      cancelLabel: '取消',
      variant: 'danger',
      onConfirm: async () => {
        try {
          await deleteAiProvider(p.id)
          message.success('已删除个人供应商')
          triggerReload(true)
        } catch (e) {
          message.error((e as Error).message)
        }
      },
    })
  }

  if (loadError) {
    return <ErrorState message={loadError} retry={() => triggerReload(false)} />
  }

  const allProviders = providers ?? []
  const modelCount = countAvailableModels(allProviders)
  const constrainedCount = countQuotaConstrainedProviders(allProviders)
  const visibleProviders =
    tab === 'mine' ? mineProviders : tab === 'shared' ? sharedProviders : platformProviders

  return (
    <div className="flex flex-col gap-5">
      <section className="zw-glass-card zw-models-hero" aria-label="模型概览">
        <div className="flex items-center justify-between gap-4 flex-wrap">
          <span className="text-caption font-semibold tracking-wide text-[var(--cds-text-tertiary)]">概览</span>
          <div className="flex items-center gap-2">
            <ZwButton
              variant="ghost"
              size="sm"
              disabled={refreshing}
              aria-label="刷新模型列表"
              onClick={() => triggerReload(false)}
            >
              <RefreshCw size={14} aria-hidden="true" className={refreshing ? 'animate-spin motion-reduce:animate-none' : undefined} />
              刷新
            </ZwButton>
            <ZwButton variant="tinted" size="sm" onClick={() => setProviderModal({})}>
              <Plus size={14} aria-hidden="true" />
              添加个人模型
            </ZwButton>
          </div>
        </div>

        <div className="grid grid-cols-2 md:grid-cols-4 gap-2.5">
          <StatTile icon={<Boxes size={16} />} label="可用模型" value={providers ? modelCount : '—'} />
          <StatTile icon={<KeyRound size={16} />} label="我的供应商" value={providers ? mineProviders.length : '—'} />
          <StatTile icon={<Users size={16} />} label="共享给我" value={providers ? sharedProviders.length : '—'} />
          <StatTile icon={<Gauge size={16} />} label="受限额约束" value={providers ? constrainedCount : '—'} />
        </div>
      </section>

      <div className="flex items-center justify-between gap-3 flex-wrap">
        <SegmentedControl<ProviderGroupTab>
          size="sm"
          value={tab}
          onChange={setTab}
          options={[
            { value: 'mine', label: `我的模型 ${mineProviders.length}` },
            { value: 'shared', label: `共享给我 ${sharedProviders.length}` },
            { value: 'platform', label: `平台提供 ${platformProviders.length}` },
          ]}
        />
        {tab === 'platform' && canManagePlatform && (
          <ZwButton variant="tinted" size="sm" onClick={() => navigate('/ai-settings')}>
            前往知微治理
          </ZwButton>
        )}
      </div>

      {!providers ? (
        <div className="grid gap-3 lg:grid-cols-2">
          <ZwSkeleton className="h-40 w-full" />
          <ZwSkeleton className="h-40 w-full" />
        </div>
      ) : visibleProviders.length === 0 ? (
        <div className="zw-glass-card">
          {tab === 'mine' && (
            <EmptyState
              title="尚未添加个人模型（BYOK）"
              hint="可绑定您自己的 DeepSeek、阿里云百炼、Kimi、GLM 或自定义网关密钥，并自主决定仅自己使用或受控共享给团队"
              action={
                <ZwButton variant="tinted" size="sm" onClick={() => setProviderModal({})}>
                  <Plus size={14} aria-hidden="true" />
                  添加个人模型
                </ZwButton>
              }
            />
          )}
          {tab === 'shared' && (
            <EmptyState
              title="暂无他人共享给您的模型"
              hint="当团队成员将个人供应商设为「指定成员可用」或「全员可用」时，授权的模型会在此展示"
            />
          )}
          {tab === 'platform' && (
            <EmptyState
              title="暂无平台级可用模型"
              hint="管理员尚未向人工对话开放平台供应商（仅设后台任务时不会出现在此处），您可在「我的模型」中绑定个人密钥"
              action={
                canManagePlatform ? (
                  <ZwButton variant="tinted" size="sm" onClick={() => navigate('/ai-settings')}>
                    前往知微治理
                  </ZwButton>
                ) : undefined
              }
            />
          )}
        </div>
      ) : (
        <div className="grid gap-3 lg:grid-cols-2">
          {visibleProviders.map((p) => (
            <ProviderCard
              key={p.id}
              provider={p}
              templates={templates}
              variant={tab}
              toggling={togglingId === p.id}
              onToggle={() => void toggleEnabled(p)}
              onShare={() => setShareModal({ provider: p, tab: 'sharing' })}
              onAnalytics={() => setShareModal({ provider: p, tab: 'analytics' })}
              onEdit={() => setProviderModal({ editing: p })}
              onRemove={() => removeProvider(p)}
            />
          ))}
        </div>
      )}

      <SubagentPreferenceCard providers={providers ?? undefined} onSaved={() => triggerReload(true)} />

      {/* 个人供应商新建/编辑弹层 */}
      {providerModal && (
        <ProviderModal
          scope="personal"
          templates={templates}
          editing={providerModal.editing}
          onClose={() => setProviderModal(null)}
          onSaved={() => {
            if (!providerModal.editing) setTab('mine')
            triggerReload(true)
          }}
        />
      )}

      {/* 共享配置与用量分析弹窗 */}
      {shareModal && (
        <ShareQuotaModal
          provider={shareModal.provider}
          initialTab={shareModal.tab}
          onClose={() => setShareModal(null)}
          onSaved={() => triggerReload(true)}
        />
      )}
    </div>
  )
}
