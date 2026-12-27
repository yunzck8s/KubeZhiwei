// 知微治理（管理员控制面）：平台级模型供应商（scope=platform）、无人值守告警分诊与降级链、受控自愈、经验审核与全局规则。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { ArrowDown, ArrowUp, BarChart3, Plus, Share2, Trash2 } from 'lucide-react'
import {
  deleteAiProvider,
  getAiSettings,
  listAiProviders,
  putAiSettings,
  updateAiProvider,
} from '../api/ai'
import type { AgentSettings, AiModel, AiProvider, AiTemplate, Effort, ModelRef, RemediationMode } from '../api/ai'
import { ProviderLogo } from '../components/ai/ProviderLogo'
import { isReadonly } from '../api/auth'
import { Card, CardTitle, CdsButton, EmptyState, ErrorState, Loading, Mono, PageHeader, SegmentedControl, useCdsConfirm } from '../components/ui'
import { DirectionalTabPanel } from '../components/motion/DirectionAwareTabs'
import { Badge, type BadgeProps } from '../components/ui/badge'
import { Combobox } from '../components/ui/combobox'
import { Input } from '../components/ui/input'
import { NumberInput } from '../components/ui/number-input'
import { Select } from '../components/ui/select'
import { Switch } from '../components/ui/switch'
import { useMessage } from '../components/ui/use-message'
import { useApp } from '../context/AppContext'
import { useOptionalAuth } from '../context/AuthContext'
import { ShareQuotaModal } from '../features/zhiwei/settings/ShareQuotaModal'
import {
  formatQuotaValue,
  formatShareModeLabel,
  isPlatformPolicyAdmin,
  normalizeShareMode,
} from '../features/zhiwei/settings/quotaUtils'
import {
  DEFAULT_REMEDIATION_COOLDOWN_MINUTES,
  DEFAULT_REMEDIATION_MAX_ACTIONS_PER_HOUR,
  isSystemProtectedNamespace,
  normalizeRemediationSettings,
  validateRemediationSettingsDraft,
} from '../lib/remediation'
import { EFFORT_LABEL, EFFORTS } from '../lib/effortLevels'
import {
  contextWindowSuffix,
  formatContextWindow,
  formatProviderBadgeLabel,
  isSubscriptionTemplate,
} from '../lib/providerTemplates'
import { MemoryTab } from './ai-settings/MemoryTab'
import { PluginCenterCard } from './ai-settings/PluginCenterCard'
import { ProviderModal } from './ai-settings/ProviderModal'
import { SidecarCard } from './ai-settings/SidecarCard'
import { SkillsTab } from './ai-settings/SkillsTab'

const modelEfforts = (m?: AiModel): Effort[] =>
  m && m.effort_levels && m.effort_levels.length > 0 ? m.effort_levels : EFFORTS

// antd Tag 色名 → Badge tone（手册 §3.3：blue / geekblue → info，cyan → interact，purple / magenta → neutral，orange → warning）
const TEMPLATE_TONE: Record<string, BadgeProps['tone']> = {
  'bailian-token-plan': 'neutral',
  'bailian-payg': 'info',
  'bailian-coding-plan': 'neutral',
  deepseek: 'info',
  'kimi-coding': 'neutral',
  'kimi-platform': 'interact',
  'glm-coding': 'info',
  'glm-platform': 'info',
  'minimax-coding': 'neutral',
  'minimax-platform': 'neutral',
  ollama: 'warning',
  custom: 'neutral',
}
const tplTone = (t: string): BadgeProps['tone'] => TEMPLATE_TONE[t] ?? 'neutral'

// Base UI Select 把空字符串当「未选择」，「未设置」选项用哨兵值表示
const UNSET = '__unset__'

const emptyRef = (): ModelRef => ({ provider_id: '', model_id: '', effort: 'high' })
const isEmptyRef = (r?: ModelRef | null) => !r || !r.provider_id || !r.model_id

// ===== 场景卡片：图标 + 标题 + 说明 + 内容 =====
function SceneCard({
  icon,
  iconColor,
  iconBg,
  title,
  desc,
  children,
}: {
  icon: string
  iconColor: string
  iconBg: string
  title: string
  desc: string
  children: React.ReactNode
}) {
  return (
    <Card pad="16px 18px">
      <div style={{ display: 'flex', alignItems: 'center', gap: 10, marginBottom: 6 }}>
        <span
          style={{
            width: 30,
            height: 30,
            borderRadius: 8,
            background: iconBg,
            color: iconColor,
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            fontSize: 13,
            fontWeight: 600,
            flex: 'none',
          }}
        >
          {icon}
        </span>
        <span style={{ fontSize: 14, fontWeight: 600 }}>{title}</span>
      </div>
      <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 400, lineHeight: 1.55, marginBottom: 12 }}>{desc}</div>
      {children}
    </Card>
  )
}

// ===== ModelRef 级联选择（供应商 + 模型 + 思考强度），卡片内纵向排布 =====
function ModelRefFields({
  providers,
  value,
  onChange,
  warnSubscription,
}: {
  providers: AiProvider[]
  value: ModelRef
  onChange: (r: ModelRef) => void
  warnSubscription?: boolean
}) {
  const selectableProviders = useMemo(
    () => providers.filter((p) => (p.enabled && (p.models ?? []).length > 0) || p.id === value.provider_id),
    [providers, value.provider_id],
  )
  const provider = providers.find((p) => p.id === value.provider_id)
  const model = (provider?.models ?? []).find((m) => m.id === value.model_id)
  const levels = modelEfforts(model)
  const fieldLabel: React.CSSProperties = { fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 5 }
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <div>
        <div style={fieldLabel}>供应商</div>
        <div className="flex items-center gap-2">
          <div className="min-w-[240px] flex-1">
            <Select
              aria-label="告警分诊供应商"
              value={value.provider_id || UNSET}
              options={[
                { value: UNSET, label: '未设置' },
                ...selectableProviders.map((p) => ({
                  value: p.id,
                  label: `${p.name}${p.enabled ? '' : '（已停用）'}`,
                  icon: <ProviderLogo provider={p} size={14} />,
                })),
              ]}
              onValueChange={(v) => {
                const p = providers.find((x) => x.id === v)
                const m = (p?.models ?? [])[0]
                onChange({
                  provider_id: p?.id ?? '',
                  model_id: m?.id ?? '',
                  effort: modelEfforts(m).includes(value.effort) ? value.effort : modelEfforts(m)[0],
                })
              }}
            />
          </div>
        </div>
      </div>
      <div>
        <div style={fieldLabel}>模型</div>
        <div className="min-w-[240px]">
          <Select
            aria-label="告警分诊模型"
            value={value.model_id || null}
            placeholder="未设置"
            options={(provider?.models ?? []).map((m) => ({
              value: m.id,
              label: `${m.label || m.id}${contextWindowSuffix(m.context_window)}`,
            }))}
            onValueChange={(v) => {
              if (!v) return
              const m = provider?.models.find((x) => x.id === v)
              onChange({
                ...value,
                model_id: v,
                effort: modelEfforts(m).includes(value.effort) ? value.effort : modelEfforts(m)[0],
              })
            }}
          />
        </div>
      </div>
      <div>
        <div style={fieldLabel}>思考强度</div>
        <SegmentedControl<Effort>
          value={value.effort}
          options={EFFORTS.map((e) => ({ label: EFFORT_LABEL[e], value: e, disabled: model ? !levels.includes(e) : true }))}
          onChange={(v) => onChange({ ...value, effort: v })}
        />
      </div>
      {model && (
        <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>
          <Mono>{model.id}</Mono>
          {model.context_window > 0 && (
            <>
              <span style={{ margin: '0 6px' }}>·</span>
              {formatContextWindow(model.context_window)} 上下文
            </>
          )}
          {model.note ? ` · ${model.note}` : ''}
        </div>
      )}
      {warnSubscription && isSubscriptionTemplate(provider?.template) && (
        <div
          style={{
            padding: '6px 10px',
            borderRadius: 6,
            background: 'var(--cds-tint-warning)',
            color: 'var(--cds-warning)',
            fontSize: 12,
            lineHeight: 1.5,
          }}
        >
          当前所选为订阅制套餐，可能含周期频控窗口或无人值守使用限制，后台自动告警分析建议优先选用按量计费方案。
        </div>
      )}
    </div>
  )
}

type GovernanceTab = 'providers' | 'scenes' | 'skills' | 'memory' | 'plugins' | 'runtime'

export function AiSettings() {
  const navigate = useNavigate()
  const auth = useOptionalAuth()
  const canManagePlatform = auth?.me
    ? isPlatformPolicyAdmin(auth.me.platform_permissions, auth.isSuperAdmin)
    : !isReadonly()
  const message = useMessage()
  const confirm = useCdsConfirm()
  const { namespaceOptions } = useApp()
  const [activeTab, setActiveTab] = useState<GovernanceTab>('providers')
  const [providers, setProviders] = useState<AiProvider[] | null>(null)
  const [templates, setTemplates] = useState<AiTemplate[]>([])
  const [loadError, setLoadError] = useState<string | null>(null)
  const [settings, setSettings] = useState<Omit<AgentSettings, 'chat_default'> | null>(null)
  const [modal, setModal] = useState<{ editing?: AiProvider } | null>(null)
  const [shareModal, setShareModal] = useState<{ provider: AiProvider; tab: 'sharing' | 'analytics' } | null>(null)
  const [savingSettings, setSavingSettings] = useState(false)
  const guardrailCardRef = useRef<HTMLDivElement | null>(null)

  const reload = useCallback(() => {
    Promise.all([listAiProviders({ scope: 'platform', view: 'manage' }), getAiSettings()])
      .then(([p, s]) => {
        setProviders(p.providers ?? [])
        setTemplates(p.templates ?? [])
        setSettings({
          investigate: s.investigate ?? emptyRef(),
          investigate_fallbacks: s.investigate_fallbacks ?? [],
          investigate_enabled: s.investigate_enabled ?? false,
          remediation: normalizeRemediationSettings(s.remediation),
        })
        setLoadError(null)
      })
      .catch((e: Error) => setLoadError(e.message))
  }, [])
  useEffect(() => {
    if (!canManagePlatform) return
    reload()
  }, [canManagePlatform, reload])

  const toggleEnabled = async (p: AiProvider) => {
    try {
      await updateAiProvider(p.id, { ...p, enabled: !p.enabled, api_key: '' })
      reload()
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  const remove = (p: AiProvider) => {
    confirm({
      title: `删除平台供应商「${p.name}」？`,
      description: '引用它的无人值守告警分诊模型与降级链配置将同步清理。',
      confirmLabel: '删除',
      cancelLabel: '取消',
      variant: 'danger',
      onConfirm: async () => {
        try {
          await deleteAiProvider(p.id)
          reload()
        } catch (e) {
          message.error((e as Error).message)
        }
      },
    })
  }

  const fallbackOptions = useMemo(() => {
    const existingKeys = new Set<string>()
    if (settings?.investigate.provider_id && settings.investigate.model_id) {
      existingKeys.add(`${settings.investigate.provider_id}|${settings.investigate.model_id}`)
    }
    for (const fb of settings?.investigate_fallbacks ?? []) {
      existingKeys.add(`${fb.provider_id}|${fb.model_id}`)
    }
    const opts: { value: string; label: string }[] = []
    for (const p of providers ?? []) {
      if (!p.enabled) continue
      for (const m of p.models ?? []) {
        const key = `${p.id}|${m.id}`
        if (existingKeys.has(key)) continue
        opts.push({ value: key, label: `${p.name} / ${m.label || m.id}` })
      }
    }
    return opts
  }, [providers, settings])

  const addFallback = (v: string) => {
    if (!v || !settings) return
    const [provider_id, model_id] = v.split('|')
    if (
      (settings.investigate.provider_id === provider_id && settings.investigate.model_id === model_id) ||
      settings.investigate_fallbacks.some((fb) => fb.provider_id === provider_id && fb.model_id === model_id)
    ) {
      message.warning('该模型已在主模型或降级链中，无需重复添加')
      return
    }
    const p = providers?.find((x) => x.id === provider_id)
    const m = p?.models.find((x) => x.id === model_id)
    const eff = modelEfforts(m).includes('high') ? 'high' : modelEfforts(m)[0]
    setSettings({ ...settings, investigate_fallbacks: [...settings.investigate_fallbacks, { provider_id, model_id, effort: eff }] })
  }

  const moveFallback = (i: number, dir: -1 | 1) => {
    if (!settings) return
    const arr = [...settings.investigate_fallbacks]
    const j = i + dir
    if (j < 0 || j >= arr.length) return
    ;[arr[i], arr[j]] = [arr[j], arr[i]]
    setSettings({ ...settings, investigate_fallbacks: arr })
  }

  const saveSettings = async () => {
    if (!settings) return
    const remediation = normalizeRemediationSettings(settings.remediation)
    const validationErr = validateRemediationSettingsDraft(remediation)
    if (validationErr) {
      if (remediation.mode !== 'off' && remediation.allowed_namespaces.length === 0) {
        guardrailCardRef.current?.scrollIntoView({ behavior: 'smooth', block: 'center' })
      }
      message.error(validationErr)
      return
    }
    setSavingSettings(true)
    try {
      await putAiSettings({
        investigate: isEmptyRef(settings.investigate) ? ({} as ModelRef) : settings.investigate,
        investigate_fallbacks: settings.investigate_fallbacks.filter((r) => !isEmptyRef(r)),
        investigate_enabled: settings.investigate_enabled,
        remediation,
      })
      message.success('治理策略已保存')
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSavingSettings(false)
    }
  }

  const nsWhitelistOptions = useMemo(
    () =>
      namespaceOptions
        .filter((o) => o.v !== '')
        .map((o) => {
          const locked = isSystemProtectedNamespace(o.v)
          return {
            value: o.v,
            label: locked ? `${o.label}（系统保护禁区）` : o.label,
            disabled: locked,
          }
        }),
    [namespaceOptions],
  )

  if (!canManagePlatform) {
    return (
      <>
        <PageHeader
          title="知微治理"
          meta="平台级模型、无人值守告警模型与全局规则"
          right={<CdsButton onClick={() => navigate('/ai-assistant')}>返回知微工作台</CdsButton>}
        />
        <Card>
          <EmptyState
            variant="readonly"
            title="无权访问知微治理"
            hint="仅平台知微管理员可维护平台供应商、告警分诊模型与全局运行参数；个人对话与个人模型请在知微工作台使用。"
            action={
              <CdsButton variant="primary" onClick={() => navigate('/ai-assistant')}>
                返回知微工作台
              </CdsButton>
            }
          />
        </Card>
      </>
    )
  }

  if (loadError) return <ErrorState message={loadError} retry={reload} />
  if (!providers || !settings) return <Loading label="加载知微治理配置…" />

  const hasSubscriptionFallback = settings.investigate_fallbacks.some((r) =>
    isSubscriptionTemplate(providers.find((p) => p.id === r.provider_id)?.template),
  )
  const rem = normalizeRemediationSettings(settings.remediation)
  const updateRem = (patch: Partial<typeof rem>) =>
    setSettings({ ...settings, remediation: { ...rem, ...patch } })
  const remModeDesc =
    rem.mode === 'off'
      ? '仅输出根因诊断报告，不开放任何写操作工具'
      : rem.mode === 'approval'
        ? 'AI 仅可生成预校验通过的待批动作卡，须运维人员在控制台点击批准后执行'
        : 'L1（重启 Pod / 滚动重启）在白名单与熔断阈值内自动执行并 45s 复核；L2（扩容 / 回滚）固定转人工待批'

  return (
    <div className="cds-page-enter">
      <PageHeader
        title="知微治理"
        meta="平台级模型、无人值守告警模型与全局规则"
        center={
          <SegmentedControl<GovernanceTab>
            size="sm"
            value={activeTab}
            onChange={(k) => setActiveTab(k)}
            options={[
              { value: 'providers', label: '平台供应商' },
              { value: 'scenes', label: '告警模型与自愈' },
              { value: 'skills', label: '诊断技能' },
              { value: 'memory', label: '经验与规范' },
              { value: 'plugins', label: '插件中心' },
              { value: 'runtime', label: '运行参数' },
            ]}
          />
        }
        right={<CdsButton onClick={() => navigate('/ai-assistant')}>返回知微工作台</CdsButton>}
      />

      {/* 知微模型轨道与链路概览（native CDS/SVG model-orbit / integration-beam） */}
      <div className="mb-3.5 flex flex-wrap items-center justify-between gap-3 rounded-bento bg-[var(--cds-surface-2)] px-4 py-3 shadow-[var(--cds-panel-shadow)]">
        <div className="flex min-w-0 items-center gap-3.5">
          <div className="relative flex size-11 shrink-0 items-center justify-center" aria-hidden="true">
            <span className="absolute inset-0 rounded-full border border-[var(--cds-border-subtle)]" />
            <span className="absolute inset-1.5 rounded-full border border-dashed border-[color-mix(in_srgb,var(--cds-clay)_45%,transparent)]" />
            <span className="relative flex size-6 items-center justify-center rounded-full bg-[color-mix(in_srgb,var(--cds-clay)_16%,transparent)] text-caption font-semibold text-[var(--cds-clay)]">
              AI
            </span>
          </div>
          <div className="min-w-0">
            <div className="text-footnote font-semibold text-[var(--cds-text-primary)]">
              平台模型路由与治理中枢
            </div>
            <div className="mt-0.5 flex flex-wrap items-center gap-2 text-caption tabular-nums text-[var(--cds-text-tertiary)]">
              <span>{providers.length} 个供应商</span>
              <span>·</span>
              <span>{settings.investigate_fallbacks.length} 级降级链</span>
              <span>·</span>
              <span>{rem.mode === 'off' ? '仅分诊' : rem.mode === 'approval' ? '拟定待批' : '受控自愈'}</span>
            </div>
          </div>
        </div>
        <div className="hidden items-center gap-2 sm:flex" aria-hidden="true">
          <span className="rounded-full bg-[var(--cds-surface-3)] px-2.5 py-1 text-caption text-[var(--cds-text-secondary)]">告警源</span>
          <span className="h-[1.5px] w-7 rounded-full bg-[linear-gradient(90deg,var(--cds-info),var(--cds-clay))]" />
          <span className="rounded-full bg-[color-mix(in_srgb,var(--cds-clay)_14%,transparent)] px-2.5 py-1 text-caption font-medium text-[var(--cds-clay)]">知微引擎</span>
          <span className="h-[1.5px] w-7 rounded-full bg-[linear-gradient(90deg,var(--cds-clay),var(--cds-success))]" />
          <span className="rounded-full bg-[var(--cds-tint-success)] px-2.5 py-1 text-caption text-[var(--cds-success)]">受控闭环</span>
        </div>
      </div>

      <DirectionalTabPanel
        activeKey={activeTab}
        index={['providers', 'scenes', 'skills', 'memory', 'plugins', 'runtime'].indexOf(activeTab)}
      >
      {activeTab === 'providers' && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12, flexWrap: 'wrap' }}>
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              此处仅维护平台级共享供应商（scope=platform）；个人对话与子代理模型由用户在知微工作台「模型与配额」自行选用
            </span>
            <CdsButton variant="primary" icon={<Plus size={14} />} onClick={() => setModal({})}>
              添加平台供应商
            </CdsButton>
          </div>
          {providers.length === 0 && (
            <Card>
              <div style={{ fontSize: 13, color: 'var(--cds-text-tertiary)', fontWeight: 600, textAlign: 'center', padding: 12 }}>
                暂无平台级供应商，点击右上角「添加平台供应商」开始配置
              </div>
            </Card>
          )}
          {providers.map((p) => {
            const sMode = normalizeShareMode(p.share_mode, 'platform')
            const summary = p.share_summary
            return (
              <Card key={p.id}>
                <div style={{ display: 'flex', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
                  <div style={{ flex: 1, minWidth: 240 }}>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 5, flexWrap: 'wrap' }}>
                      <ProviderLogo provider={p} size={22} />
                      <span style={{ fontSize: 14, fontWeight: 600 }}>{p.name}</span>
                      <Badge tone={tplTone(p.template)}>{formatProviderBadgeLabel(p.template, templates)}</Badge>
                      <Badge tone={sMode === 'private' ? 'neutral' : 'info'}>
                        {formatShareModeLabel(p.share_mode, 'platform')}
                      </Badge>
                      {sMode === 'specific_users' && summary && (
                        <Badge className="tabular-nums">已授权 {summary.shared_user_count} 人</Badge>
                      )}
                      {summary?.pool_enabled && (summary.pool_limit ?? 0) > 0 && (
                        <Badge tone="info" className="tabular-nums">
                          总池 {formatQuotaValue((summary.pool_quota_mode as 'cost' | 'weighted_tokens' | 'turns' | 'unlimited') || 'cost', summary.pool_used ?? 0, (summary.pool_currency as 'CNY' | 'USD') || 'CNY')} / {formatQuotaValue((summary.pool_quota_mode as 'cost' | 'weighted_tokens' | 'turns' | 'unlimited') || 'cost', summary.pool_limit ?? 0, (summary.pool_currency as 'CNY' | 'USD') || 'CNY')}
                        </Badge>
                      )}
                      {!p.enabled && <Badge>已停用</Badge>}
                    </div>
                    <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>
                      <Mono>{p.base_url || '—'}</Mono>
                      <span style={{ margin: '0 10px' }}>·</span>
                      <Mono>{p.api_key || '—'}</Mono>
                      <span style={{ margin: '0 10px' }}>·</span>
                      <span className="tabular-nums">{(p.models ?? []).length}</span> 个模型
                    </div>
                  </div>
                  <div className="flex items-center gap-1.5">
                    <Switch aria-label={`启用 ${p.name}`} checked={p.enabled} onCheckedChange={() => toggleEnabled(p)} />
                    <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>启用</span>
                  </div>
                  <CdsButton
                    variant="tinted"
                    icon={<Share2 size={14} />}
                    onClick={() => setShareModal({ provider: p, tab: 'sharing' })}
                  >
                    配额策略
                  </CdsButton>
                  <CdsButton
                    icon={<BarChart3 size={14} />}
                    onClick={() => setShareModal({ provider: p, tab: 'analytics' })}
                  >
                    用量统计
                  </CdsButton>
                  <CdsButton onClick={() => setModal({ editing: p })}>编辑</CdsButton>
                  <CdsButton variant="danger" onClick={() => remove(p)}>
                    删除
                  </CdsButton>
                </div>
              </Card>
            )
          })}
        </div>
      )}

      {activeTab === 'scenes' && (
        <div>
          <div style={{ display: 'flex', alignItems: 'flex-end', justifyContent: 'space-between', margin: '2px 0 12px' }}>
            <div>
              <div style={{ fontSize: 15, fontWeight: 600 }}>无人值守告警分诊与自愈护栏</div>
              <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 400, marginTop: 3 }}>
                配置后台告警自动分诊主模型、备用降级链与受控自愈边界；交互式个人对话模型由用户在工作台自主选择
              </div>
            </div>
            <CdsButton variant="primary" loading={savingSettings} onClick={saveSettings}>
              {savingSettings ? '保存中…' : '保存设置'}
            </CdsButton>
          </div>

          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit,minmax(320px,1fr))', gap: 16, marginBottom: 16 }}>
            <SceneCard
              icon="◇"
              iconColor="var(--cds-series-cyan)"
              iconBg="var(--cds-tint-cyan)"
              title="告警自动分诊主模型"
              desc="新触发告警后台无人值守分诊使用的平台模型；调用失败时按下方备用降级链依次尝试"
            >
              <ModelRefFields
                providers={providers}
                value={settings.investigate}
                onChange={(r) => setSettings({ ...settings, investigate: r })}
                warnSubscription
              />
            </SceneCard>
            <SceneCard
              icon="✦"
              iconColor="var(--cds-series-purple)"
              iconBg="var(--cds-tint-purple)"
              title="自动告警分析与自愈"
              desc="开启后新触发告警自动在后台分诊并推送通知，并可按安全护栏启用告警受控自愈"
            >
              <div className="flex items-center gap-1.5">
                <Switch
                  aria-label="启用自动告警分诊"
                  checked={settings.investigate_enabled}
                  onCheckedChange={(v) => setSettings({ ...settings, investigate_enabled: v })}
                />
                <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>启用自动告警分诊</span>
              </div>

              <div
                style={{
                  marginTop: 12,
                  paddingTop: 12,
                  borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
                }}
              >
                <div style={{ fontSize: 12, fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-text-secondary)', marginBottom: 8 }}>
                  告警受控自愈
                </div>
                <SegmentedControl<RemediationMode>
                  size="sm"
                  value={rem.mode}
                  onChange={(mode) => updateRem({ mode })}
                  options={[
                    { value: 'off', label: '仅分诊' },
                    { value: 'approval', label: '拟定待批' },
                    { value: 'auto', label: '受控自愈' },
                  ]}
                />
                <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', lineHeight: 1.5, marginTop: 8 }}>
                  {remModeDesc}
                </div>
                {!settings.investigate_enabled && rem.mode !== 'off' && (
                  <div
                    style={{
                      marginTop: 8,
                      padding: '6px 10px',
                      borderRadius: 6,
                      background: 'var(--cds-tint-warning)',
                      color: 'var(--cds-warning)',
                      fontSize: 12,
                      lineHeight: 1.5,
                    }}
                  >
                    当前未开启「自动告警分诊」，仅在控制台手动发起分析时才会触发分诊与待批预案（且手动触发恒降级为待批）。
                  </div>
                )}
              </div>
            </SceneCard>
          </div>

          <div
            ref={guardrailCardRef}
            className="cds-grid-collapse"
            data-open={rem.mode !== 'off' ? 'true' : 'false'}
          >
            <div className="cds-grid-collapse-inner">
              <div style={{ padding: '2px 2px 16px' }}>
                <Card>
                  <CardTitle>告警受控自愈 · 安全护栏</CardTitle>
                  <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 400, marginTop: -8, marginBottom: 14 }}>
                    能力沙箱仅开放 4 个受控 MCP 动作（无 Shell / kubectl 任意写权限）；保存前必须显式配置业务命名空间白名单
                  </div>

                  <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(280px, 1fr))', gap: 14 }}>
                    <div>
                      <div style={{ fontSize: 12, fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-text-secondary)', marginBottom: 6 }}>
                        生效命名空间白名单（必选）
                      </div>
                      <Combobox
                        multiple
                        allowCreate
                        aria-label="生效命名空间白名单"
                        status={rem.mode !== 'off' && rem.allowed_namespaces.length === 0 ? 'warning' : undefined}
                        value={rem.allowed_namespaces}
                        options={nsWhitelistOptions}
                        placeholder="选择或输入业务命名空间（如 default）"
                        onValueChange={(next) => {
                          const vals = next.map(String)
                          const blocked = vals.filter((ns) => isSystemProtectedNamespace(ns))
                          if (blocked.length > 0) {
                            // 固定 key：Combobox 回车创建标签时 onValueChange 可能连触两次，同 key 原地更新，只留一条提示
                            message.warning({ content: `系统/监控/存储命名空间（${blocked.join(', ')}）属不可绕过禁区，已自动拦截`, key: 'ai-ns-blocked' })
                          }
                          updateRem({
                            allowed_namespaces: vals.filter((ns) => !isSystemProtectedNamespace(ns)),
                          })
                        }}
                      />
                    </div>

                    <div>
                      <div style={{ fontSize: 12, fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-text-secondary)', marginBottom: 6 }}>
                        排除工作负载黑名单（可选）
                      </div>
                      <Combobox
                        multiple
                        allowCreate
                        aria-label="排除工作负载黑名单"
                        tokenSeparators={[',', ' ']}
                        value={rem.excluded_workloads}
                        placeholder="输入 deployment 名或 ns/name 回车添加（kubea 已默认硬排除）"
                        onValueChange={(vals) => updateRem({ excluded_workloads: vals.map(String) })}
                      />
                    </div>

                    <div>
                      <div style={{ fontSize: 12, fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-text-secondary)', marginBottom: 6 }}>
                        单工作负载冷却时间（分钟）
                      </div>
                      <div className="flex items-center gap-2">
                        {/* NumberInput 自己保留输入草稿：合法且在范围内实时上报，失焦时夹到 [5, 1440] 并取整，清空回到默认值 */}
                        <div className="w-[120px] shrink-0">
                          <NumberInput
                            aria-label="单工作负载冷却时间（分钟）"
                            min={5}
                            max={1440}
                            precision={0}
                            value={rem.cooldown_minutes}
                            onChange={(v) => updateRem({ cooldown_minutes: v ?? DEFAULT_REMEDIATION_COOLDOWN_MINUTES })}
                          />
                        </div>
                        <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                          分钟（同负载冷却期内降级为待批）
                        </span>
                      </div>
                    </div>

                    <div>
                      <div style={{ fontSize: 12, fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-text-secondary)', marginBottom: 6 }}>
                        全集群每小时自动自愈上限
                      </div>
                      <div className="flex items-center gap-2">
                        <div className="w-[120px] shrink-0">
                          <NumberInput
                            aria-label="全集群每小时自动自愈上限"
                            min={1}
                            max={50}
                            precision={0}
                            value={rem.max_actions_per_hour}
                            onChange={(v) => updateRem({ max_actions_per_hour: v ?? DEFAULT_REMEDIATION_MAX_ACTIONS_PER_HOUR })}
                          />
                        </div>
                        <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                          次/小时（超限自动熔断转待批）
                        </span>
                      </div>
                    </div>

                    <div style={{ gridColumn: '1 / -1' }}>
                      <div style={{ fontSize: 12, fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-text-secondary)', marginBottom: 6 }}>
                        外部控制台地址（可选，用于群消息附带审批深链）
                      </div>
                      <Input
                        aria-label="外部控制台地址"
                        value={rem.external_console_url}
                        placeholder="如 https://kubea.example.com"
                        onValueChange={(v) => updateRem({ external_console_url: v })}
                      />
                    </div>
                  </div>

                  <div
                    style={{
                      marginTop: 14,
                      padding: '10px 12px',
                      borderRadius: 8,
                      background: 'var(--cds-surface-3)',
                      fontSize: 12,
                      color: 'var(--cds-text-secondary)',
                      lineHeight: 1.6,
                    }}
                  >
                    <div>L1（自动执行或待批）：重建单个异常无状态 Pod、滚动重启无状态 Deployment</div>
                    <div>L2（固定人工待批）：无状态 Deployment 扩容（单次最多 +2，上限 20）、回滚至上一版本 ReplicaSet</div>
                    <div>
                      不可绕过硬禁区：系统/监控/存储命名空间、KubeZhiwei 自身组件（<Mono>app=kubea</Mono>）、StatefulSet / Job / 挂载 PVC
                      的有状态负载、OOM 隔离取证 Pod（<Mono>kubea.io/oom-dump=quarantined</Mono>）
                    </div>
                  </div>
                </Card>
              </div>
            </div>
          </div>

          <Card>
            <CardTitle>告警分诊备用降级链</CardTitle>
            <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 600, marginTop: -8, marginBottom: 12 }}>
              告警分析主模型调用失败时，按以下顺序依次尝试平台备用模型
            </div>
            <div style={{ display: 'flex', flexDirection: 'column', gap: 8, marginBottom: 10 }}>
              {settings.investigate_fallbacks.length === 0 && (
                <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>未配置降级模型</div>
              )}
              {settings.investigate_fallbacks.map((r, i) => {
                const prov = providers.find((p) => p.id === r.provider_id)
                const mod = (prov?.models ?? []).find((m) => m.id === r.model_id)
                const levels = modelEfforts(mod)
                const pname = prov?.name ?? r.provider_id
                return (
                  <div
                    key={i}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      gap: 10,
                      background: 'var(--cds-surface-3)',
                      borderRadius: 'var(--cds-radius)',
                      padding: '7px 12px',
                    }}
                  >
                    <span
                      className="tabular-nums"
                      style={{
                        width: 20,
                        height: 20,
                        borderRadius: 6,
                        background: 'var(--cds-fill-secondary)',
                        color: 'var(--cds-text-secondary)',
                        fontSize: 11,
                        fontWeight: 600,
                        display: 'inline-flex',
                        alignItems: 'center',
                        justifyContent: 'center',
                        flex: 'none',
                      }}
                    >
                      {i + 1}
                    </span>
                    <ProviderLogo provider={prov} size={16} />
                    <span style={{ fontSize: 13, fontWeight: 600 }}>
                      {pname} / {mod?.label || r.model_id}
                    </span>
                    <div className="w-[120px] shrink-0">
                      <Select
                        aria-label={`第 ${i + 1} 个降级模型的思考强度`}
                        value={r.effort}
                        options={EFFORTS.map((e) => ({
                          value: e,
                          label: EFFORT_LABEL[e],
                          disabled: mod ? !levels.includes(e) : false,
                        }))}
                        onValueChange={(v) => {
                          if (!v) return
                          const arr = [...settings.investigate_fallbacks]
                          arr[i] = { ...r, effort: v as Effort }
                          setSettings({ ...settings, investigate_fallbacks: arr })
                        }}
                      />
                    </div>
                    <span style={{ flex: 1 }} />
                    <CdsButton aria-label="上移该回退模型" size="icon" icon={<ArrowUp size={14} />} disabled={i === 0} onClick={() => moveFallback(i, -1)} />
                    <CdsButton
                      aria-label="下移该回退模型"
                      size="icon"
                      icon={<ArrowDown size={14} />}
                      disabled={i === settings.investigate_fallbacks.length - 1}
                      onClick={() => moveFallback(i, 1)}
                    />
                    <CdsButton
                      aria-label="删除该回退模型"
                      size="icon"
                      variant="ghost"
                      style={{ color: 'var(--cds-error)' }}
                      icon={<Trash2 size={14} />}
                      onClick={() =>
                        setSettings({
                          ...settings,
                          investigate_fallbacks: settings.investigate_fallbacks.filter((_, idx) => idx !== i),
                        })
                      }
                    />
                  </div>
                )
              })}
            </div>
            {hasSubscriptionFallback && (
              <div
                style={{
                  marginBottom: 10,
                  padding: '6px 10px',
                  borderRadius: 6,
                  background: 'var(--cds-tint-warning)',
                  color: 'var(--cds-warning)',
                  fontSize: 12,
                  lineHeight: 1.5,
                }}
              >
                降级链中包含订阅制套餐，可能受周期频控或无人值守条款限制，建议优先配置按量计费方案作为兜底。
              </div>
            )}
            <div className="min-w-[260px] max-w-[420px]">
              <Select
                aria-label="添加降级模型"
                value={null}
                placeholder="＋ 添加降级模型…"
                options={fallbackOptions}
                onValueChange={(v) => {
                  if (v) addFallback(v)
                }}
              />
            </div>
          </Card>
        </div>
      )}

      {activeTab === 'skills' && <SkillsTab />}
      {activeTab === 'memory' && <MemoryTab initialTab="experiences" />}
      {activeTab === 'plugins' && <PluginCenterCard />}
      {activeTab === 'runtime' && <SidecarCard />}
      </DirectionalTabPanel>

      {modal && (
        <ProviderModal
          scope="platform"
          templates={templates}
          editing={modal.editing}
          onClose={() => setModal(null)}
          onSaved={reload}
        />
      )}

      {shareModal && (
        <ShareQuotaModal
          provider={shareModal.provider}
          initialTab={shareModal.tab}
          onClose={() => setShareModal(null)}
          onSaved={reload}
        />
      )}
    </div>
  )
}
