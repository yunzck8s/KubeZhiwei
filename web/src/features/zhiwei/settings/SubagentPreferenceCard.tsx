import { useEffect, useMemo, useState } from 'react'
import { getUserAiPreferences, listAiProviders, putUserAiPreferences } from '../../../api/ai'
import type { AiModel, AiProvider, Effort, UserAiPreferences } from '../../../api/ai'
import { ProviderLogo } from '../../../components/ai/ProviderLogo'
import { ErrorState, SegmentedControl } from '../../../components/ui'
import { Combobox } from '../../../components/ui/combobox'
import type { SelectOption } from '../../../components/ui/combobox-model'
import { Switch } from '../../../components/ui/switch'
import { useMessage } from '../../../components/ui/use-message'
import { EFFORTS, EFFORT_LABEL } from '../../../lib/effortLevels'
import { contextWindowSuffix } from '../../../lib/providerTemplates'
import {
  ZwBadge,
  ZwButton,
  ZwCard,
  ZwCardContent,
  ZwCardDescription,
  ZwCardHeader,
  ZwCardTitle,
  ZwSkeleton,
} from '../ui/primitives'

const modelEfforts = (m?: AiModel): Effort[] =>
  m && m.effort_levels && m.effort_levels.length > 0 ? m.effort_levels : EFFORTS

export interface SubagentPreferenceCardProps {
  providers?: AiProvider[]
  onSaved?: (prefs: UserAiPreferences) => void
  className?: string
}

export function SubagentPreferenceCard({ providers: externalProviders, onSaved, className }: SubagentPreferenceCardProps) {
  const message = useMessage()
  const [loaded, setLoaded] = useState(false)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [internalProviders, setInternalProviders] = useState<AiProvider[]>([])
  const [prefs, setPrefs] = useState<UserAiPreferences | null>(null)

  const [enabled, setEnabled] = useState(true)
  const [providerId, setProviderId] = useState('')
  const [modelId, setModelId] = useState('')
  const [effort, setEffort] = useState<Effort>('medium')

  const providers = externalProviders ?? internalProviders

  const [reloadTick, setReloadTick] = useState(0)

  const retryLoad = () => {
    setLoadError(null)
    setLoaded(false)
    setReloadTick((t) => t + 1)
  }

  useEffect(() => {
    let alive = true
    getUserAiPreferences()
      .then((p) => {
        if (!alive) return
        setPrefs(p)
        setEnabled(p.subagent_enabled ?? true)
        setProviderId(p.subagent_provider_id ?? '')
        setModelId(p.subagent_model_id ?? '')
        setEffort((p.subagent_effort as Effort) || 'medium')
        setLoadError(null)
        setLoaded(true)
      })
      .catch((e: Error) => {
        if (!alive) return
        setLoadError(e.message)
        setLoaded(true)
      })
    return () => {
      alive = false
    }
  }, [reloadTick])

  useEffect(() => {
    if (externalProviders) return
    let alive = true
    listAiProviders({ include_platform: true })
      .then((provRes) => {
        if (!alive) return
        setInternalProviders(provRes.providers ?? [])
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [externalProviders, reloadTick])

  const enabledProviders = useMemo(
    () =>
      providers.filter(
        (p) => (p.enabled && (p.models ?? []).length > 0 && p.my_quota?.allowed !== false) || p.id === providerId,
      ),
    [providers, providerId],
  )

  const selectedProvider = useMemo(
    () => enabledProviders.find((p) => p.id === providerId) ?? providers.find((p) => p.id === providerId),
    [enabledProviders, providers, providerId],
  )
  const selectedModel = useMemo(
    () => (selectedProvider?.models ?? []).find((m) => m.id === modelId),
    [selectedProvider, modelId],
  )
  const supportedEfforts = modelEfforts(selectedModel)

  const modelOptions = useMemo(() => {
    const opts: SelectOption<string>[] = [
      {
        value: '',
        label: '默认沿用主模型（随对话主模型自动匹配）',
        keywords: '默认沿用主模型 inherit main',
      },
    ]
    for (const p of enabledProviders) {
      for (const m of p.models ?? []) {
        opts.push({
          value: `${p.id}|${m.id}`,
          keywords: `${p.name} ${m.label} ${m.id}`,
          label: `${p.name} / ${m.label || m.id}${contextWindowSuffix(m.context_window)}`,
          icon: <ProviderLogo provider={p} size={14} />,
        })
      }
    }
    return opts
  }, [enabledProviders])

  const selectedModelValue = providerId && modelId ? `${providerId}|${modelId}` : ''

  const dirty =
    prefs !== null &&
    (enabled !== (prefs.subagent_enabled ?? true) ||
      providerId !== (prefs.subagent_provider_id ?? '') ||
      modelId !== (prefs.subagent_model_id ?? '') ||
      effort !== ((prefs.subagent_effort as Effort) || 'medium'))

  const handleModelChange = (val: string) => {
    if (!val) {
      setProviderId('')
      setModelId('')
      return
    }
    const sep = val.indexOf('|')
    const pid = sep >= 0 ? val.slice(0, sep) : ''
    const mid = sep >= 0 ? val.slice(sep + 1) : ''
    const p = providers.find((x) => x.id === pid)
    const m = (p?.models ?? []).find((x) => x.id === mid)
    const levels = modelEfforts(m)
    setProviderId(pid)
    setModelId(mid)
    if (!levels.includes(effort)) {
      setEffort(levels[0] ?? 'medium')
    }
  }

  const handleSave = async () => {
    setSaving(true)
    try {
      const updated = await putUserAiPreferences({
        ...(prefs ?? {}),
        subagent_enabled: enabled,
        subagent_provider_id: providerId,
        subagent_model_id: modelId,
        subagent_effort: effort,
      })
      setPrefs(updated)
      onSaved?.(updated)
      message.success('子代理偏好已保存')
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  if (loadError) {
    return <ErrorState message={loadError} retry={retryLoad} />
  }

  return (
    <ZwCard className={className}>
      <ZwCardHeader>
        <div className="min-w-0">
          <div className="flex items-center gap-2 flex-wrap">
            <ZwCardTitle>只读子代理偏好</ZwCardTitle>
            <ZwBadge tone={enabled ? 'interact' : 'neutral'}>{enabled ? '默认启用' : '默认关闭'}</ZwBadge>
          </div>
          <ZwCardDescription className="mt-1">
            复杂排查时并行分派 k8s-inspector / obs-investigator / host-explorer 只读取证；支持跨供应商指定轻量高速模型以降低耗时与成本
          </ZwCardDescription>
        </div>
        <ZwButton
          variant={dirty ? 'primary' : 'secondary'}
          size="sm"
          loading={saving}
          disabled={!loaded || !dirty}
          onClick={() => void handleSave()}
        >
          {saving ? '保存中…' : dirty ? '保存偏好' : '已保存'}
        </ZwButton>
      </ZwCardHeader>

      <ZwCardContent>
        {!loaded ? (
          <div className="flex flex-col gap-2.5 pt-1">
            <ZwSkeleton className="h-8 w-64" />
            <ZwSkeleton className="h-9 w-full" />
          </div>
        ) : (
          <div className="grid grid-cols-1 md:grid-cols-3 gap-4 pt-1">
            <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-3 flex flex-col justify-between gap-2">
              <div>
                <div className="text-footnote font-medium text-ink">默认启用只读子代理</div>
                <div className="text-caption text-ink-tertiary mt-1 leading-relaxed">
                  开启后新对话默认允许主代理并行拉起只读调查子代理，仍可在工作台单轮按需开关
                </div>
              </div>
              <div className="flex items-center gap-2 pt-1">
                <Switch checked={enabled} onCheckedChange={setEnabled} aria-label="默认启用只读子代理" />
                <span className="text-footnote text-ink-secondary">{enabled ? '已开启' : '已关闭'}</span>
              </div>
            </div>

            <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-3 flex flex-col gap-2">
              <div className="text-footnote font-medium text-ink">子代理模型</div>
              <Combobox
                aria-label="子代理模型"
                value={selectedModelValue}
                options={modelOptions}
                onValueChange={(v) => handleModelChange(v === null ? '' : String(v))}
                disabled={!enabled}
              />
              <div className="text-caption text-ink-tertiary">
                {selectedModel
                  ? `已选：${selectedProvider?.name ?? providerId} / ${selectedModel.id}${contextWindowSuffix(selectedModel.context_window)}`
                  : '未指定时将自动沿用当前会话主模型'}
              </div>
            </div>

            <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-3 flex flex-col gap-2">
              <div className="text-footnote font-medium text-ink">子代理默认思考强度</div>
              <div>
                <SegmentedControl<Effort>
                  size="sm"
                  value={effort}
                  options={EFFORTS.map((e) => ({
                    value: e,
                    label: EFFORT_LABEL[e],
                    disabled: !enabled || (Boolean(selectedModel) && !supportedEfforts.includes(e)),
                  }))}
                  onChange={setEffort}
                />
              </div>
              <div className="text-caption text-ink-tertiary">
                子代理侧重快速检索与收敛证据，通常建议选择「低」或「中」
              </div>
            </div>
          </div>
        )}
      </ZwCardContent>
    </ZwCard>
  )
}
