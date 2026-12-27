import { useEffect, useMemo, useState } from 'react'
import { Trash2, Zap } from 'lucide-react'
import {
  getProviderSharing,
  getProviderUsageAnalytics,
  listProviderShareCandidates,
  putProviderSharing,
} from '../../../api/ai'
import type {
  AiProvider,
  ProviderQuotaPool,
  ProviderShareRule,
  QuotaCurrency,
  QuotaMode,
  QuotaPeriod,
  ShareCandidateUser,
} from '../../../api/ai'
import { ProviderLogo } from '../../../components/ai/ProviderLogo'
import { CdsButton, ConfirmationDialog, ErrorState, Mono, SegmentedControl } from '../../../components/ui'
import { Alert } from '../../../components/ui/alert'
import { Checkbox } from '../../../components/ui/checkbox'
import { NumberInput } from '../../../components/ui/number-input'
import { RadioGroup, RadioGroupItem } from '../../../components/ui/radio-group'
import { Select } from '../../../components/ui/select'
import { Switch } from '../../../components/ui/switch'
import { useMessage } from '../../../components/ui/use-message'
import { useDebouncedValue } from '../../../hooks/useDebouncedValue'
import { ZwBadge, ZwButton, ZwSkeleton } from '../ui/primitives'
import { SearchBox } from './SearchBox'
import { ShareRuleRowEditor } from './ShareRuleRowEditor'
import { ShareUsageAnalyticsView } from './ShareUsageAnalyticsView'
import { CURRENCY_OPTIONS, QUOTA_MODE_OPTIONS, QUOTA_PERIOD_OPTIONS, defaultLimitForQuotaMode } from './shareRuleOptions'
import {
  DEFAULT_OUTPUT_WEIGHT,
  buildWeightedTokensFormula,
  estimateTokenCost,
  filterShareCandidates,
  formatCurrencyAmount,
  formatQuotaModeLabel,
  formatQuotaPeriodLabel,
  getCandidateDisplayLabel,
  getCandidateUserId,
  getRecommendedQuotaSpec,
  normalizeShareAnalytics,
  normalizeShareMode,
  resolveReferenceModelPrice,
  type NormalizedShareAnalytics,
} from './quotaUtils'

const SUBSCRIPTION_TURNS_TEMPLATES = new Set([
  'bailian-coding-plan',
  'kimi-coding',
  'glm-coding',
  'minimax-coding',
])

export interface ShareQuotaModalProps {
  provider: AiProvider
  initialTab?: 'sharing' | 'analytics'
  onClose: () => void
  onSaved: () => void
}

function makeDefaultRule(
  providerId: string,
  targetUserId: string,
  template: string,
  targetUserName?: string,
): ProviderShareRule {
  const rec = getRecommendedQuotaSpec(template)
  return {
    provider_id: providerId,
    target_user_id: targetUserId,
    target_user_name: targetUserName,
    quota_mode: rec.quota_mode,
    currency: rec.default_currency,
    quota_limit: defaultLimitForQuotaMode(rec.quota_mode),
    period: rec.default_period,
    output_weight: DEFAULT_OUTPUT_WEIGHT,
    enabled: true,
  }
}

export function ShareQuotaModal({
  provider,
  initialTab = 'sharing',
  onClose,
  onSaved,
}: ShareQuotaModalProps) {
  const message = useMessage()
  const [activeTab, setActiveTab] = useState<'sharing' | 'analytics'>(initialTab)
  const isPlatform = (provider.owner_scope || 'platform') === 'platform'
  const recSpec = useMemo(() => getRecommendedQuotaSpec(provider.template), [provider.template])

  // ===== 共享与配额策略状态 =====
  const [sharingLoaded, setSharingLoaded] = useState(false)
  const [sharingError, setSharingError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)

  const [shareMode, setShareMode] = useState<'private' | 'specific_users' | 'all_users'>(() =>
    normalizeShareMode(provider.share_mode, provider.owner_scope),
  )
  const [sharedModels, setSharedModels] = useState<string[]>(() => provider.shared_models ?? [])
  const [modelSubsetMode, setModelSubsetMode] = useState<'all' | 'subset'>(() =>
    (provider.shared_models ?? []).length > 0 ? 'subset' : 'all',
  )
  const [pool, setPool] = useState<ProviderQuotaPool>(() => ({
    provider_id: provider.id,
    quota_mode: recSpec.quota_mode,
    currency: recSpec.default_currency,
    quota_limit: defaultLimitForQuotaMode(recSpec.quota_mode),
    period: recSpec.default_period,
    output_weight: DEFAULT_OUTPUT_WEIGHT,
    enabled: false,
  }))
  const [wildcardRule, setWildcardRule] = useState<ProviderShareRule>(() =>
    makeDefaultRule(provider.id, '*', provider.template, '全员默认上限'),
  )
  const [wildcardEnabled, setWildcardEnabled] = useState(false)
  const [userRules, setUserRules] = useState<ProviderShareRule[]>([])

  const [pricingScopeKey, setPricingScopeKey] = useState<string>('*')

  const [candidateQuery, setCandidateQuery] = useState('')
  const debouncedQuery = useDebouncedValue(candidateQuery, 260)
  const [candidates, setCandidates] = useState<ShareCandidateUser[]>([])
  const [settledCandidatesKey, setSettledCandidatesKey] = useState('')
  const candidatesKey =
    activeTab === 'sharing' && shareMode !== 'private' ? `${provider.id}:${shareMode}:${debouncedQuery}` : ''
  const candidatesLoading = Boolean(candidatesKey) && settledCandidatesKey !== candidatesKey

  const [analyticsPeriod, setAnalyticsPeriod] = useState<QuotaPeriod>(recSpec.default_period)
  const [analyticsTick, setAnalyticsTick] = useState(0)
  const analyticsKey = activeTab === 'analytics' ? `${provider.id}:${analyticsPeriod}:${analyticsTick}` : ''
  const [settledAnalyticsKey, setSettledAnalyticsKey] = useState('')
  const analyticsLoading = Boolean(analyticsKey) && settledAnalyticsKey !== analyticsKey
  const [analyticsError, setAnalyticsError] = useState<string | null>(null)
  const [analytics, setAnalytics] = useState<NormalizedShareAnalytics | null>(null)

  const [sharingTick, setSharingTick] = useState(0)

  const retrySharing = () => {
    setSharingError(null)
    setSharingLoaded(false)
    setSharingTick((t) => t + 1)
  }

  useEffect(() => {
    let alive = true
    getProviderSharing(provider.id)
      .then((cfg) => {
        if (!alive) return
        setShareMode(normalizeShareMode(cfg.share_mode, provider.owner_scope))
        const nextSharedModels = cfg.shared_models ?? []
        setSharedModels(nextSharedModels)
        setModelSubsetMode(nextSharedModels.length > 0 ? 'subset' : 'all')
        if (cfg.pool) {
          setPool({
            provider_id: provider.id,
            quota_mode: cfg.pool.quota_mode || recSpec.quota_mode,
            currency: cfg.pool.currency || recSpec.default_currency,
            quota_limit: cfg.pool.quota_limit ?? 0,
            period: cfg.pool.period || recSpec.default_period,
            output_weight: cfg.pool.output_weight > 0 ? cfg.pool.output_weight : DEFAULT_OUTPUT_WEIGHT,
            enabled: Boolean(cfg.pool.enabled),
          })
        }
        const allRules = cfg.shares ?? []
        const wc = allRules.find((r) => r.target_user_id === '*')
        if (wc) {
          setWildcardRule({
            ...wc,
            output_weight: wc.output_weight > 0 ? wc.output_weight : DEFAULT_OUTPUT_WEIGHT,
          })
          setWildcardEnabled(true)
        } else {
          setWildcardRule(makeDefaultRule(provider.id, '*', provider.template, '全员默认上限'))
          setWildcardEnabled(false)
        }
        setUserRules(
          allRules
            .filter((r) => r.target_user_id !== '*')
            .map((r) => ({
              ...r,
              output_weight: r.output_weight > 0 ? r.output_weight : DEFAULT_OUTPUT_WEIGHT,
            })),
        )
        setSharingError(null)
        setSharingLoaded(true)
      })
      .catch((e: Error) => {
        if (!alive) return
        setSharingError(e.message)
        setSharingLoaded(true)
      })
    return () => {
      alive = false
    }
  }, [provider.id, provider.owner_scope, provider.template, recSpec.default_currency, recSpec.default_period, recSpec.quota_mode, sharingTick])

  useEffect(() => {
    if (!candidatesKey) return
    let cancelled = false
    listProviderShareCandidates(debouncedQuery || undefined, provider.id)
      .then((rows) => {
        if (!cancelled) {
          setCandidates(rows ?? [])
          setSettledCandidatesKey(candidatesKey)
        }
      })
      .catch(() => {
        if (!cancelled) {
          setCandidates([])
          setSettledCandidatesKey(candidatesKey)
        }
      })
    return () => {
      cancelled = true
    }
  }, [candidatesKey, debouncedQuery, provider.id])

  const retryAnalytics = () => {
    setAnalyticsError(null)
    setAnalyticsTick((t) => t + 1)
  }

  useEffect(() => {
    if (!analyticsKey) return
    let alive = true
    getProviderUsageAnalytics(provider.id, { period: analyticsPeriod })
      .then((res) => {
        if (!alive) return
        setAnalytics(normalizeShareAnalytics(res))
        setAnalyticsError(null)
        setSettledAnalyticsKey(analyticsKey)
      })
      .catch((e: Error) => {
        if (!alive) return
        setAnalyticsError(e.message)
        setSettledAnalyticsKey(analyticsKey)
      })
    return () => {
      alive = false
    }
  }, [analyticsKey, analyticsPeriod, provider.id])

  const excludedCandidateIdSet = useMemo(() => {
    const set = new Set(userRules.map((r) => r.target_user_id))
    if (provider.owner_user_id) set.add(provider.owner_user_id)
    return set
  }, [provider.owner_user_id, userRules])
  const selectedUserIdSet = useMemo(() => new Set(userRules.map((r) => r.target_user_id)), [userRules])
  const filteredCandidates = useMemo(
    () => filterShareCandidates(candidates, candidateQuery, excludedCandidateIdSet),
    [candidates, candidateQuery, excludedCandidateIdSet],
  )

  const toggleSharedModel = (modelId: string, checked: boolean) => {
    setSharedModels((prev) => {
      const set = new Set(prev)
      if (checked) set.add(modelId)
      else set.delete(modelId)
      return Array.from(set)
    })
  }

  const applyRecommendedPreset = () => {
    setPool((prev) => ({
      ...prev,
      quota_mode: recSpec.quota_mode,
      period: recSpec.default_period,
      currency: recSpec.default_currency,
      quota_limit:
        prev.quota_mode === recSpec.quota_mode ? prev.quota_limit : defaultLimitForQuotaMode(recSpec.quota_mode),
    }))
    if (wildcardEnabled) {
      setWildcardRule((prev) => ({
        ...prev,
        quota_mode: recSpec.quota_mode,
        period: recSpec.default_period,
        currency: recSpec.default_currency,
        quota_limit:
          prev.quota_mode === recSpec.quota_mode ? prev.quota_limit : defaultLimitForQuotaMode(recSpec.quota_mode),
      }))
    }
    message.info(`已套用系统推荐口径：${formatQuotaModeLabel(recSpec.quota_mode)} · ${formatQuotaPeriodLabel(recSpec.default_period)}`)
  }

  const addCandidateRule = (u: ShareCandidateUser) => {
    const uid = getCandidateUserId(u)
    if (!uid || selectedUserIdSet.has(uid)) return
    setUserRules((prev) => [
      ...prev,
      makeDefaultRule(provider.id, uid, provider.template, getCandidateDisplayLabel(u)),
    ])
  }

  const updateUserRule = (uid: string, patch: Partial<ProviderShareRule>) => {
    setUserRules((prev) => prev.map((r) => (r.target_user_id === uid ? { ...r, ...patch } : r)))
  }

  const removeUserRule = (uid: string) => {
    setUserRules((prev) => prev.filter((r) => r.target_user_id !== uid))
  }

  const currentPriceRef = useMemo(
    () =>
      resolveReferenceModelPrice(
        provider.template,
        pricingScopeKey === '*' ? undefined : pricingScopeKey,
        provider.model_pricing,
      ),
    [provider.template, pricingScopeKey, provider.model_pricing],
  )

  const subscriptionUsesCost =
    SUBSCRIPTION_TURNS_TEMPLATES.has(provider.template) &&
    currentPriceRef.input_per_1m + currentPriceRef.output_per_1m <= 0 &&
    ((pool.enabled && pool.quota_mode === 'cost') ||
      (shareMode === 'all_users' && wildcardEnabled && wildcardRule.quota_mode === 'cost') ||
      userRules.some((r) => r.quota_mode === 'cost'))

  const handleSave = async () => {
    if (sharingError || !sharingLoaded) return
    if (shareMode === 'specific_users' && userRules.length === 0) {
      message.warning(`选择「${isPlatform ? '指定成员对话' : '指定成员'}」时，请至少添加 1 位共享成员`)
      return
    }
    if (shareMode !== 'private' && modelSubsetMode === 'subset' && sharedModels.length === 0) {
      message.warning('已选择「仅开放指定模型子集」，请至少勾选 1 个模型')
      return
    }
    setSaving(true)
    try {
      const effectiveSharedModels = shareMode === 'private' || modelSubsetMode === 'all' ? [] : sharedModels
      const shares: ProviderShareRule[] = shareMode === 'private' ? [] : [...userRules]
      if (shareMode === 'all_users' && wildcardEnabled) {
        shares.unshift({ ...wildcardRule, target_user_id: '*' })
      }
      await putProviderSharing(provider.id, {
        share_mode: shareMode,
        shared_models: effectiveSharedModels,
        pool: { ...pool, provider_id: provider.id },
        shares,
      })
      message.success('共享与配额配置已保存')
      onSaved()
      onClose()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  const sampleCost = estimateTokenCost(currentPriceRef, 10_000, 0, 0, 2_000)

  return (
    <ConfirmationDialog
      open
      size="xl"
      onClose={onClose}
      onConfirm={activeTab === 'sharing' ? () => void handleSave() : undefined}
      confirmLabel="保存策略"
      cancelLabel="取消"
      confirmLoading={saving}
      confirmDisabled={activeTab === 'sharing' && (Boolean(sharingError) || !sharingLoaded)}
      footer={
        activeTab === 'analytics' ? (
          <ZwButton variant="secondary" size="md" onClick={onClose}>
            关闭
          </ZwButton>
        ) : undefined
      }
      title={
        <div className="flex items-center justify-between gap-3 flex-wrap pr-1">
          <div className="flex items-center gap-2 min-w-0">
            <ProviderLogo provider={provider} size={20} />
            <span className="truncate">{provider.name}</span>
            <ZwBadge tone="neutral">共享与用量</ZwBadge>
          </div>
          <SegmentedControl<'sharing' | 'analytics'>
            size="sm"
            value={activeTab}
            onChange={(t) => {
              if (t === 'analytics') {
                setAnalyticsError(null)
                setAnalyticsTick((tick) => tick + 1)
              }
              setActiveTab(t)
            }}
            options={[
              { value: 'sharing', label: '共享与配额' },
              { value: 'analytics', label: '用量统计' },
            ]}
          />
        </div>
      }
    >
      {activeTab === 'sharing' && (
        <div className="flex flex-col gap-4 pt-1">
          {sharingError ? (
            <ErrorState message={sharingError} retry={retrySharing} />
          ) : !sharingLoaded ? (
            <div className="flex flex-col gap-3">
              <ZwSkeleton className="h-12 w-full" />
              <ZwSkeleton className="h-28 w-full" />
              <ZwSkeleton className="h-32 w-full" />
            </div>
          ) : (
            <>
              <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] p-3.5 flex flex-col gap-3">
                <div className="flex items-center justify-between gap-3 flex-wrap">
                  <div>
                    <div className="text-body font-medium text-ink">
                      {isPlatform ? '开放策略与适用范围' : '共享范围'}
                    </div>
                    <div className="text-caption text-ink-tertiary mt-0.5">
                      {isPlatform
                        ? '控制平台供应商向工作台人工对话开放的范围；定时巡检与告警分诊始终可用'
                        : '共享仅开放接口调用额度；他人绝不可见您的 API Key 与上游网关地址'}
                    </div>
                  </div>
                  <SegmentedControl<'private' | 'specific_users' | 'all_users'>
                    size="sm"
                    value={shareMode}
                    onChange={setShareMode}
                    options={
                      isPlatform
                        ? [
                            { value: 'private', label: '仅后台任务' },
                            { value: 'specific_users', label: '指定成员对话' },
                            { value: 'all_users', label: '全员可用' },
                          ]
                        : [
                            { value: 'private', label: '仅自己' },
                            { value: 'specific_users', label: '指定成员' },
                            { value: 'all_users', label: '全员可用' },
                          ]
                    }
                  />
                </div>

                {shareMode === 'private' ? (
                  <div className="pt-2 border-t border-[var(--cds-border-subtle)] text-footnote text-ink-secondary leading-relaxed">
                    {isPlatform
                      ? '当前设为「仅后台任务」：仅告警自动分诊与定时巡检等无人值守任务可调用，不对任何人工对话（包括管理员）开放。'
                      : '当前设为「仅自己」：仅您本人对话可用，不对外共享，也不受共享总池限制。'}
                  </div>
                ) : (
                  <div className="pt-2 border-t border-[var(--cds-border-subtle)] flex flex-col gap-2.5">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <span className="text-footnote font-medium text-ink-secondary">开放共享的模型范围</span>
                      <RadioGroup
                        aria-label="开放共享的模型范围"
                        className="flex-row gap-4"
                        value={modelSubsetMode}
                        onValueChange={(value) => {
                          const nextMode = value as 'all' | 'subset'
                          setModelSubsetMode(nextMode)
                          if (nextMode === 'all') {
                            setSharedModels([])
                          } else if (sharedModels.length === 0) {
                            const defaults = (provider.models ?? [])
                              .filter((m) => !m.default_disabled)
                              .map((m) => m.id)
                            setSharedModels(
                              defaults.length > 0 ? defaults : (provider.models ?? []).map((m) => m.id),
                            )
                          }
                        }}
                      >
                        <label className="inline-flex cursor-pointer items-center gap-1.5 text-body">
                          <RadioGroupItem value="all" />
                          开放全部启用模型
                        </label>
                        <label className="inline-flex cursor-pointer items-center gap-1.5 text-body">
                          <RadioGroupItem value="subset" />
                          仅开放指定模型子集
                        </label>
                      </RadioGroup>
                    </div>
                    {modelSubsetMode === 'subset' && (
                      <div className="flex flex-wrap gap-2">
                        {(provider.models ?? []).map((m) => (
                          <label key={m.id} className="inline-flex cursor-pointer items-center gap-1.5">
                            <Checkbox
                              checked={sharedModels.includes(m.id)}
                              onCheckedChange={(checked) => toggleSharedModel(m.id, checked)}
                            />
                            <span className="text-footnote text-ink">
                              {m.label || m.id}
                              <span className="text-caption text-ink-tertiary ml-1">({m.id})</span>
                            </span>
                          </label>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </div>

              {shareMode !== 'private' && (
              <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] p-3.5 flex flex-col gap-3">
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-2 flex-wrap">
                    <ZwBadge tone="interact">
                      <Zap size={12} aria-hidden="true" />
                      系统推荐计费口径：{formatQuotaModeLabel(recSpec.quota_mode)} · {formatQuotaPeriodLabel(recSpec.default_period)}
                    </ZwBadge>
                    <span className="text-caption text-ink-tertiary">{recSpec.reason}</span>
                  </div>
                  <ZwButton variant="tinted" size="xs" onClick={applyRecommendedPreset}>
                    套用推荐口径
                  </ZwButton>
                </div>

                <div className="flex items-center justify-between gap-3 pt-2 border-t border-[var(--cds-border-subtle)] flex-wrap">
                  <div>
                    <div className="text-body font-medium text-ink">共享总池上限（Provider Pool）</div>
                    <div className="text-caption text-ink-tertiary mt-0.5">
                      {isPlatform
                        ? '限制人工对话在同一周期内的总消耗上限；告警分诊与定时巡检后台任务不计入总池'
                        : '限制所有受邀共享成员在同一周期内的总消耗上限；归属者本人用量不占总池'}
                    </div>
                  </div>
                  <div className="flex items-center gap-2">
                    <Switch aria-label="共享总池熔断" checked={pool.enabled} onCheckedChange={(v) => setPool((prev) => ({ ...prev, enabled: v }))} />
                    <span className="text-footnote text-ink-secondary">{pool.enabled ? '已启用总池熔断' : '不设总池上限'}</span>
                  </div>
                </div>

                {pool.enabled && (
                  <div className="grid grid-cols-1 sm:grid-cols-4 gap-3 pt-1">
                    <div>
                      <div className="text-caption text-ink-tertiary mb-1">额度模式</div>
                      <Select<QuotaMode>
                        aria-label="总池额度模式"
                        value={pool.quota_mode}
                        options={QUOTA_MODE_OPTIONS}
                        onValueChange={(v) => {
                          if (!v) return
                          setPool((prev) => ({
                            ...prev,
                            quota_mode: v,
                            quota_limit:
                              prev.quota_mode === v ? prev.quota_limit : defaultLimitForQuotaMode(v),
                          }))
                        }}
                      />
                    </div>
                    <div>
                      <div className="text-caption text-ink-tertiary mb-1">统计周期</div>
                      <Select<QuotaPeriod>
                        aria-label="总池统计周期"
                        value={pool.period}
                        options={QUOTA_PERIOD_OPTIONS}
                        onValueChange={(v) => v && setPool((prev) => ({ ...prev, period: v }))}
                      />
                    </div>
                    {pool.quota_mode === 'cost' && (
                      <div>
                        <div className="text-caption text-ink-tertiary mb-1">币种</div>
                        <Select<QuotaCurrency>
                          aria-label="总池币种"
                          value={pool.currency}
                          options={CURRENCY_OPTIONS}
                          onValueChange={(v) => v && setPool((prev) => ({ ...prev, currency: v }))}
                        />
                      </div>
                    )}
                    {pool.quota_mode === 'weighted_tokens' && (
                      <div>
                        <div className="text-caption text-ink-tertiary mb-1">输出权重 (Out×W)</div>
                        <NumberInput
                          aria-label="总池输出权重"
                          min={1}
                          max={20}
                          step={0.5}
                          value={pool.output_weight}
                          onChange={(v) =>
                            setPool((prev) => ({
                              ...prev,
                              output_weight: typeof v === 'number' && v > 0 ? v : DEFAULT_OUTPUT_WEIGHT,
                            }))
                          }
                        />
                      </div>
                    )}
                    {pool.quota_mode !== 'unlimited' && (
                      <div>
                        <div className="text-caption text-ink-tertiary mb-1">
                          总池限额（{pool.quota_mode === 'cost' ? pool.currency : pool.quota_mode === 'weighted_tokens' ? '加权 Token' : '轮次'}）
                        </div>
                        <NumberInput
                          aria-label="总池限额"
                          min={0}
                          value={pool.quota_limit}
                          onChange={(v) =>
                            setPool((prev) => ({
                              ...prev,
                              quota_limit: typeof v === 'number' && v >= 0 ? v : 0,
                            }))
                          }
                        />
                      </div>
                    )}
                  </div>
                )}

                {pool.enabled && pool.quota_mode === 'weighted_tokens' && (
                  <div className="text-caption text-ink-secondary rounded-cds-sm bg-[var(--cds-surface-2)] px-3 py-2 tabular-nums">
                    加权计算公式：<Mono>{buildWeightedTokensFormula(pool.output_weight)}</Mono>
                  </div>
                )}
              </div>
              )}

              {subscriptionUsesCost && (
                <Alert
                  tone="warning"
                  showIcon
                  title="当前为订阅套餐模板，系统参考单价默认为 0"
                  description="按「费用 (cost)」计量可能无法准确扣减额度，建议改用「轮次 + 5h 滑窗」，或先在供应商「编辑」中补充参考单价。"
                />
              )}

              {shareMode !== 'private' &&
                (pool.quota_mode === 'cost' ||
                  (shareMode === 'all_users' && wildcardEnabled && wildcardRule.quota_mode === 'cost') ||
                  userRules.some((r) => r.quota_mode === 'cost')) && (
                <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] p-3.5 flex flex-col gap-2">
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div>
                      <div className="text-body font-medium text-ink">参考计费单价概览（每百万 Token）</div>
                      <div className="text-caption text-ink-tertiary">
                        如需覆写各模型 Input / Cache / Output 单价，请返回列表点击该供应商的「编辑」按钮修改
                      </div>
                    </div>
                    <div className="min-w-[190px]">
                    <Select
                      size="sm"
                      aria-label="参考单价对象"
                      value={pricingScopeKey}
                      onValueChange={(v) => setPricingScopeKey(v ?? '*')}
                      options={[
                        { value: '*', label: '全部模型默认单价 (*)' },
                        ...(provider.models ?? []).map((m) => ({
                          value: m.id,
                          label: m.label ? `${m.label} (${m.id})` : m.id,
                        })),
                      ]}
                    />
                    </div>
                  </div>
                  <div className="text-caption text-ink-secondary tabular-nums flex flex-wrap gap-x-4 gap-y-1">
                    <span>币种：{currentPriceRef.currency}</span>
                    <span>Input：{currentPriceRef.input_per_1m}</span>
                    <span>Cache Write：{currentPriceRef.cache_write_per_1m}</span>
                    <span>Cache Read：{currentPriceRef.cache_read_per_1m}</span>
                    <span>Output：{currentPriceRef.output_per_1m}</span>
                  </div>
                  <div className="text-caption text-ink-tertiary tabular-nums">
                    模拟计费预览（10K Input + 2K Output）：约{' '}
                    <span className="text-ink font-medium">{formatCurrencyAmount(sampleCost, currentPriceRef.currency)}</span>
                    {`（当前来源：${currentPriceRef.source === 'custom' ? '自定义覆写' : '系统内置目录'}）`}
                  </div>
                </div>
              )}

              {shareMode === 'all_users' && (
                <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] p-3.5 flex flex-col gap-3">
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div>
                      <div className="text-body font-medium text-ink">全员默认单人上限（*）</div>
                      <div className="text-caption text-ink-tertiary">
                        未单独配置覆写规则的用户统一受此单人周期额度限制
                      </div>
                    </div>
                    <Switch aria-label="全员默认单人上限" checked={wildcardEnabled} onCheckedChange={setWildcardEnabled} />
                  </div>
                  {wildcardEnabled && (
                    <ShareRuleRowEditor
                      who="全员默认"
                      rule={wildcardRule}
                      onChange={(patch) => setWildcardRule((prev) => ({ ...prev, ...patch }))}
                    />
                  )}
                </div>
              )}

              {shareMode !== 'private' && (
                <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] p-3.5 flex flex-col gap-3">
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div>
                      <div className="text-body font-medium text-ink">
                        {shareMode === 'specific_users' ? '指定成员与配额规则' : '单用户配额覆写（可选）'}
                      </div>
                      <div className="text-caption text-ink-tertiary">
                        搜索平台成员并设置独立周期额度、加权权重或启停开关
                      </div>
                    </div>
                    <SearchBox
                      placeholder="搜索用户名 / 姓名…"
                      width={220}
                      value={candidateQuery}
                      onChange={setCandidateQuery}
                      onKeyDown={(e) => {
                        if (e.nativeEvent.isComposing || e.keyCode === 229) return
                        if (e.key === 'Enter' && filteredCandidates[0]) {
                          e.preventDefault()
                          addCandidateRule(filteredCandidates[0])
                        }
                      }}
                    />
                  </div>

                  {candidatesLoading ? (
                    <ZwSkeleton className="h-8 w-full" />
                  ) : filteredCandidates.length > 0 ? (
                    <div className="flex flex-wrap gap-1.5 max-h-24 overflow-y-auto">
                      {filteredCandidates.slice(0, 20).map((u) => {
                        const uid = getCandidateUserId(u)
                        return (
                          <ZwButton key={uid} variant="outline" size="xs" onClick={() => addCandidateRule(u)}>
                            + {getCandidateDisplayLabel(u)}
                          </ZwButton>
                        )
                      })}
                    </div>
                  ) : (
                    <div className="text-caption text-ink-muted">
                      {candidateQuery.trim() ? '未匹配到可添加的成员' : '暂无更多可添加成员'}
                    </div>
                  )}

                  {userRules.length === 0 ? (
                    <Alert
                      tone={shareMode === 'specific_users' ? 'warning' : 'info'}
                      showIcon
                      title={
                        shareMode === 'specific_users'
                          ? '请从上方搜索并勾选至少 1 位允许使用该供应商的成员'
                          : '暂无单用户覆写规则；成员将遵循「全员默认上限」或总池上限'
                      }
                    />
                  ) : (
                    <div className="flex flex-col gap-2">
                      {userRules.map((rule) => (
                        <div
                          key={rule.target_user_id}
                          className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-2)] p-2.5 flex flex-col gap-2"
                        >
                          <div className="flex items-center justify-between gap-2">
                            <div className="flex items-center gap-2 min-w-0">
                              <Switch
                                size="sm"
                                aria-label={`启用 ${rule.target_user_name || rule.target_user_id} 的额度规则`}
                                checked={rule.enabled}
                                onCheckedChange={(v) => updateUserRule(rule.target_user_id, { enabled: v })}
                              />
                              <span className="text-body font-medium text-ink truncate">
                                {rule.target_user_name || rule.target_user_id}
                              </span>
                              <Mono style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>{rule.target_user_id}</Mono>
                            </div>
                            <CdsButton
                              size="icon"
                              variant="ghost"
                              style={{ color: 'var(--cds-error)' }}
                              aria-label="移除共享成员"
                              icon={<Trash2 size={14} aria-hidden="true" />}
                              onClick={() => removeUserRule(rule.target_user_id)}
                            />
                          </div>
                          <ShareRuleRowEditor
                            who={rule.target_user_name || rule.target_user_id}
                            rule={rule}
                            onChange={(patch) => updateUserRule(rule.target_user_id, patch)}
                          />
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )}
            </>
          )}
        </div>
      )}

      {activeTab === 'analytics' && (
        <ShareUsageAnalyticsView
          period={analyticsPeriod}
          onPeriodChange={(p) => {
            setAnalyticsError(null)
            setAnalyticsPeriod(p)
          }}
          loading={analyticsLoading}
          error={analyticsError}
          analytics={analytics}
          onRetry={retryAnalytics}
        />
      )}
    </ConfirmationDialog>
  )
}
