// 供应商添加/编辑弹层：二级供应商聚合、计费方案分段切换、自定义 12 款图标池与在线拉取模型（遵循 DESIGN.md 单闭合边框铁律）。
// 表单：react-hook-form + zod（校验规则见 lib/providerForm.ts，提示文字与迁移前 submit() 逐条一致），错误显示在字段下方。
import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { createAiProvider, fetchAiProviderModels, updateAiProvider } from '../../api/ai'
import type { AgentApiProtocol, AiProvider, AiTemplate, ModelPricingOverride, ProviderOwnerScope, ProviderShareMode } from '../../api/ai'
import { ConfirmationDialog, SegmentedControl } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Form, useZodForm } from '../../components/ui/form'
import { Input, PasswordInput } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { MONO } from '../../lib/format'
import {
  buildProviderRequest,
  buildProviderSchema,
  type ModalEditableModel,
  type ProviderFormValues,
} from '../../lib/providerForm'
import {
  AGENT_API_PROTOCOL_OPTIONS,
  OPENAI_COMPAT_QUICK_PRESETS,
  buildInitialEditableModels,
  canEditProviderBaseUrl,
  canFetchProviderModels,
  contextWindowToInputText,
  defaultProtocolForTemplate,
  groupTemplatesByVendor,
  isOpenAICompatPreset,
  isOpenAIProtocol,
  resolvePlanName,
} from '../../lib/providerTemplates'
import { GroupField, CustomLogoPicker, VendorGrid } from './ProviderPickers'
import { ProviderField, ProviderModelList } from './ProviderModelList'
import { ProviderPricingPanel } from './ProviderPricingPanel'

const modelsKeyOf = (rows: ModalEditableModel[]) => JSON.stringify(rows.map((m) => [m.checked, m.id, m.context_window]))

const HINT = 'text-footnote text-[var(--cds-text-tertiary)]'

const MINIMAX_REGIONS = [
  { label: '国内站 api.minimaxi.com', url: 'https://api.minimaxi.com/anthropic' },
  { label: '国际站 api.minimax.io', url: 'https://api.minimax.io/anthropic' },
]

export function ProviderModal({
  templates,
  editing,
  scope = 'personal',
  onClose,
  onSaved,
}: {
  templates: AiTemplate[]
  /** 传入则为编辑模式 */
  editing?: AiProvider
  /** 归属作用域：personal（个人 BYOK）| platform（平台治理） */
  scope?: ProviderOwnerScope
  onClose: () => void
  onSaved: () => void
}) {
  const bodyRef = useRef<HTMLDivElement>(null)
  const modelsErrorId = useId()
  const availableTemplates = useMemo(
    () => (editing || scope !== 'personal' ? templates : templates.filter((t) => t.template !== 'ollama')),
    [editing, scope, templates],
  )
  const vendorGroups = useMemo(() => groupTemplatesByVendor(availableTemplates), [availableTemplates])

  const [initialTpl] = useState<AiTemplate | undefined>(() =>
    editing ? templates.find((t) => t.template === editing.template) : (availableTemplates[0] ?? templates[0]),
  )
  const [template, setTemplate] = useState(editing?.template ?? initialTpl?.template ?? 'custom')
  const [logo, setLogo] = useState<string>(() => {
    if (editing) return editing.logo || (editing.template === 'custom' ? 'none' : '')
    return initialTpl?.default_logo || (initialTpl?.template === 'custom' ? 'none' : '')
  })
  const [shareMode, setShareMode] = useState<ProviderShareMode>(() => (scope === 'platform' ? 'all_users' : 'private'))
  const [submitting, setSubmitting] = useState(false)
  // 只放接口失败 / 拉取模型失败的提示；表单校验错误显示在字段下方
  const [error, setError] = useState<string | null>(null)
  const [fetching, setFetching] = useState(false)
  const [fetchMsg, setFetchMsg] = useState<string | null>(null)
  const [modelPricing, setModelPricing] = useState<Record<string, ModelPricingOverride>>(() => editing?.model_pricing ?? {})

  const curTemplate = templates.find((t) => t.template === template)
  const curVendorGroup = vendorGroups.find((g) => g.plans.some((p) => p.template === template)) ?? vendorGroups[0]
  const isCustom = template === 'custom'
  const isOpenAIPreset = isOpenAICompatPreset(template)
  const isMinimax = template === 'minimax-coding' || template === 'minimax-platform'
  const showBaseUrl =
    canEditProviderBaseUrl(curTemplate, template) ||
    Boolean(editing && editing.base_url && curTemplate && editing.base_url !== curTemplate.base_url)
  const showFetchModels = canFetchProviderModels(curTemplate, template)
  const editAllModelFields = isCustom || isOpenAIPreset || template === 'ollama' || Boolean(editing)
  const showProtocolSelector = isCustom || isOpenAIPreset || Boolean(editing?.api_protocol)

  const initialProtocol = editing?.api_protocol ?? defaultProtocolForTemplate(initialTpl, editing?.template ?? initialTpl?.template ?? 'custom')
  const schema = buildProviderSchema({ requireApiKey: !editing, showBaseUrl })
  const form = useZodForm(schema, {
    // 与迁移前一致：只在点「添加 / 保存」时校验；提交后由 reValidateMode: 'onChange' 随输入重校验
    mode: 'onSubmit',
    defaultValues: {
      name: editing?.name ?? '',
      apiKey: '',
      baseUrl: editing?.base_url ?? initialTpl?.base_url ?? '',
      authStyle: isOpenAIProtocol(initialProtocol) ? 'auth_token' : (editing?.auth_style ?? initialTpl?.auth_style ?? 'api_key'),
      apiProtocol: initialProtocol,
      models: editing
        ? buildInitialEditableModels(editing.models, true, initialTpl?.models)
        : buildInitialEditableModels(initialTpl?.models ?? [], false),
    },
    // 首个错误字段的聚焦由下方 effect 统一处理（Select 没有 ref 出口，RHF 的默认聚焦会跳过它）
    shouldFocusError: false,
  })
  const { baseUrl, authStyle, apiProtocol: watchedProtocol, models } = form.watch()
  const apiProtocol: AgentApiProtocol = watchedProtocol ?? defaultProtocolForTemplate(curTemplate, template)
  const isLockedBearer = isOpenAIProtocol(apiProtocol)
  const { isSubmitted, submitCount, errors } = form.formState
  const modelsError = errors.models?.root?.message ?? errors.models?.message

  const setModels = (next: ModalEditableModel[]) =>
    form.setValue('models', next, { shouldDirty: true, shouldValidate: isSubmitted })

  // 提交过一次后，勾选 / 标识 / 窗口任一变化都要重新校验整个清单（重复标识、至少勾选一个是跨行规则，单行 setValue 刷新不了）
  const modelsKey = modelsKeyOf(models)
  // 切换供应商 / 方案会整体换掉清单（pickTemplate），那一次变化不是用户在清单里的编辑，不重新校验（否则刚清掉的错误又冒出来）
  const skipModelsKeyRef = useRef<string | null>(null)
  useEffect(() => {
    const skip = skipModelsKeyRef.current === modelsKey
    skipModelsKeyRef.current = null
    if (isSubmitted && !skip) void form.trigger('models')
  }, [modelsKey, isSubmitted, form])

  // 提交校验失败：聚焦第一个出错的控件；只剩清单整体错误（没有控件带 aria-invalid）时，把错误文字滚进可视区
  useEffect(() => {
    if (submitCount === 0) return
    const invalid = bodyRef.current?.querySelector<HTMLElement>(':is(input, button, textarea)[aria-invalid="true"]')
    if (invalid) invalid.focus()
    else document.getElementById(modelsErrorId)?.scrollIntoView({ block: 'nearest' })
  }, [submitCount, modelsErrorId])

  const trimmedBaseUrl = baseUrl.trim()
  const isMinimaxCn = /^https:\/\/api\.minimaxi\.com(?:\/|$)/i.test(trimmedBaseUrl)
  const isMinimaxGlobal = /^https:\/\/api\.minimax\.io(?:\/|$)/i.test(trimmedBaseUrl)

  // 新建模式切换供应商或二级方案：仅更新接口地址、鉴权、图标与默认模型，绝不覆盖用户未填的名称输入框（保持动态 placeholder）
  const pickTemplate = (t: AiTemplate) => {
    const nextProto = defaultProtocolForTemplate(t, t.template)
    setTemplate(t.template)
    setLogo(t.default_logo || (t.template === 'custom' ? 'none' : ''))
    form.setValue('baseUrl', t.base_url)
    form.setValue('apiProtocol', nextProto)
    form.setValue('authStyle', isOpenAIProtocol(nextProto) ? 'auth_token' : (t.auth_style || 'api_key'))
    const nextModels = buildInitialEditableModels(t.models ?? [], false)
    // 清单内容没变时 effect 不会再跑，不能留着标记，否则会吞掉用户之后的第一次编辑
    skipModelsKeyRef.current = modelsKeyOf(nextModels) === modelsKey ? null : modelsKeyOf(nextModels)
    form.setValue('models', nextModels)
    form.clearErrors()
    setError(null)
    setFetchMsg(null)
  }

  const applyOpenAIQuickPreset = (presetId: (typeof OPENAI_COMPAT_QUICK_PRESETS)[number]['id']) => {
    const preset = OPENAI_COMPAT_QUICK_PRESETS.find((p) => p.id === presetId)
    if (!preset) return
    form.setValue('apiProtocol', 'openai-completions', { shouldDirty: true })
    form.setValue('authStyle', 'auth_token', { shouldDirty: true })
    form.setValue('baseUrl', preset.baseUrl, { shouldDirty: true, shouldValidate: isSubmitted })
    setLogo(preset.logo)
    if (preset.modelId && models.every((m) => !m.id.trim())) {
      setModels([
        {
          id: preset.modelId,
          label: preset.modelLabel || preset.modelId,
          context_window: preset.contextWindow,
          effort_levels: ['low', 'medium', 'high'],
          checked: true,
          manual: true,
        },
      ])
    }
  }

  const fetchModels = async () => {
    setFetching(true)
    setError(null)
    setFetchMsg(null)
    try {
      const res = await fetchAiProviderModels({
        ...(editing ? { id: editing.id } : {}),
        template,
        base_url: baseUrl.trim(),
        auth_style: isLockedBearer ? 'auth_token' : authStyle,
        api_protocol: apiProtocol,
        api_key: form.getValues('apiKey').trim(),
        owner_scope: (editing?.owner_scope as ProviderOwnerScope | undefined) ?? scope,
      })
      const existing = new Set(models.map((m) => m.id))
      const added: ModalEditableModel[] = (res.models ?? [])
        .filter((m) => m.id && !existing.has(m.id))
        .map((m) => ({ ...m, context_window: contextWindowToInputText(m.context_window), checked: true, manual: true }))
      if (added.length > 0) setModels([...models, ...added])
      setFetchMsg(added.length > 0 ? `已追加 ${added.length} 个模型，核对后保存` : '未发现可追加的新模型')
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setFetching(false)
    }
  }

  const onSubmit = async (values: ProviderFormValues) => {
    if (submitting) return
    setSubmitting(true)
    setError(null)
    try {
      const req = buildProviderRequest(values, {
        editing,
        scope,
        template,
        isCustom,
        showBaseUrl,
        logo,
        templateDefaultLogo: curTemplate?.default_logo,
        shareMode,
        modelPricing,
      })
      if (req.kind === 'update') await updateAiProvider(req.id, req.body)
      else await createAiProvider(req.body)
      onSaved()
      onClose()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setSubmitting(false)
    }
  }

  const shareOptions: { value: ProviderShareMode; label: string }[] =
    scope === 'platform'
      ? [
          { value: 'all_users', label: '全员可用' },
          { value: 'specific_users', label: '指定成员对话' },
          { value: 'private', label: '仅后台任务' },
        ]
      : [
          { value: 'private', label: '仅自己' },
          { value: 'specific_users', label: '指定成员' },
          { value: 'all_users', label: '全员可用' },
        ]

  return (
    <ConfirmationDialog
      open
      title={
        editing
          ? `编辑${scope === 'platform' ? '平台' : '个人'}供应商：${editing.name}`
          : `添加${scope === 'platform' ? '平台' : '个人'}供应商`
      }
      size="lg"
      onClose={onClose}
      onConfirm={() => form.handleSubmit(onSubmit)()}
      confirmLabel={editing ? '保存' : '添加'}
      cancelLabel="取消"
      confirmLoading={submitting}
    >
      <div ref={bodyRef} className="mt-2">
        <Form form={form} onSubmit={onSubmit} className="gap-0">
          {/* 一级供应商网格（仅添加模式） */}
          {!editing && (
            <VendorGrid vendorGroups={vendorGroups} currentVendor={curVendorGroup?.vendor} scope={scope} onPick={pickTemplate} />
          )}

          {!editing && (
            <GroupField label="初始共享范围" className="mb-3.5">
              <SegmentedControl<ProviderShareMode> value={shareMode} onChange={setShareMode} options={shareOptions} />
              <div className={HINT}>
                {scope === 'platform'
                  ? shareMode === 'private'
                    ? '仅告警分诊与定时巡检后台任务可用，不开放人工对话（后续可在「配额策略」细化成员额度）'
                    : '创建后可在列表点击「配额策略」配置共享总池与指定成员限额'
                  : shareMode === 'private'
                    ? '仅本人对话可用；后续可在「共享与额度」开启团队共享与用量上限'
                    : '创建后可在「共享与额度」设定总池与访客可用额度（归属者本人不占共享配额）'}
              </div>
            </GroupField>
          )}

          {/* 二级方案分段切换与单行提示（消除首尾重复渲染） */}
          {!editing && curVendorGroup && curVendorGroup.plans.length > 1 && (
            <GroupField label="计费与接入方案" className="mb-3.5">
              <SegmentedControl<string>
                value={template}
                options={curVendorGroup.plans.map((p) => ({ value: p.template, label: resolvePlanName(p) }))}
                onChange={(tplId) => {
                  const next = curVendorGroup.plans.find((p) => p.template === tplId)
                  if (next) pickTemplate(next)
                }}
              />
              {curTemplate?.doc && <div className={`${HINT} leading-normal`}>{curTemplate.doc}</div>}
            </GroupField>
          )}

          {!editing && curVendorGroup && curVendorGroup.plans.length <= 1 && curTemplate?.doc && (
            <div className={`${HINT} -mt-0.5 mb-3 leading-normal`}>{curTemplate.doc}</div>
          )}

          {/* 自定义供应商图标选择池与 OpenAI 兼容预设（新建与编辑均支持图标，新建支持快捷预设） */}
          {isCustom && <CustomLogoPicker logo={logo} onChange={setLogo} />}
          {!editing && isCustom && (
            <GroupField label="OpenAI 兼容快捷预设" className="mb-3.5">
              <div className="flex flex-wrap items-center gap-1.5">
                {OPENAI_COMPAT_QUICK_PRESETS.map((preset) => {
                  const active = isLockedBearer && baseUrl.trim() === preset.baseUrl
                  return (
                    <button
                      key={preset.id}
                      type="button"
                      aria-pressed={active}
                      onClick={() => applyOpenAIQuickPreset(preset.id)}
                      className={
                        active
                          ? 'h-[var(--cds-h-control--xs)] cursor-pointer rounded-cds border-0 bg-[var(--cds-tint-interact)] px-2.5 text-footnote font-medium text-[var(--cds-interact-text)] shadow-[inset_0_0_0_1px_var(--cds-interact)] outline-none'
                          : 'h-[var(--cds-h-control--xs)] cursor-pointer rounded-cds border-0 bg-[var(--cds-surface-3)] px-2.5 text-footnote font-medium text-[var(--cds-text-secondary)] outline-none'
                      }
                    >
                      {preset.label}
                    </button>
                  )
                })}
              </div>
              <div className={HINT}>点击可快速填入 vLLM、OneAPI、Qwen 或 DeepSeek OpenAI 兼容端点</div>
            </GroupField>
          )}

          <div className="mb-3.5 flex flex-wrap items-start gap-3">
            <ProviderField
              name="name"
              label="名称（可选）"
              className="w-auto min-w-[200px] flex-1"
              render={({ field, controlProps }) => (
                <Input
                  {...controlProps}
                  name={field.name}
                  value={field.value as string}
                  onValueChange={field.onChange}
                  onBlur={field.onBlur}
                  placeholder={curTemplate?.name ?? '供应商名称'}
                />
              )}
            />
            <ProviderField
              name="apiKey"
              label={`接口密钥${editing ? '（留空表示不变）' : ''}`}
              className="w-auto min-w-[200px] flex-1"
              render={({ field, controlProps }) => (
                <PasswordInput
                  {...controlProps}
                  style={{ fontFamily: MONO }}
                  name={field.name}
                  value={field.value as string}
                  onValueChange={field.onChange}
                  onBlur={field.onBlur}
                  placeholder={editing ? editing.api_key : '请输入接口密钥'}
                  autoComplete="new-password"
                  spellCheck={false}
                />
              )}
            />
          </div>

          {showProtocolSelector && (
            <div className="mb-3.5 flex flex-wrap items-start gap-3">
              <ProviderField
                name="apiProtocol"
                label="API 协议"
                className="w-auto min-w-[220px] flex-1"
                render={({ field, controlProps }) => (
                  <Select
                    {...controlProps}
                    aria-label="API 协议"
                    value={(field.value as AgentApiProtocol | undefined) ?? apiProtocol}
                    onValueChange={(v) => {
                      const next = (v ?? 'anthropic-messages') as AgentApiProtocol
                      field.onChange(next)
                      if (isOpenAIProtocol(next)) {
                        form.setValue('authStyle', 'auth_token', { shouldDirty: true })
                      }
                    }}
                    options={[...AGENT_API_PROTOCOL_OPTIONS]}
                  />
                )}
              />
              {isLockedBearer ? (
                <div className="flex min-w-[220px] flex-1 flex-col gap-1.5">
                  <div className="text-body font-medium text-foreground">鉴权方式</div>
                  <div className="flex h-[var(--cds-h-control)] items-center rounded-cds bg-[var(--cds-surface-3)] px-3 text-footnote text-[var(--cds-text-secondary)]">
                    Authorization: Bearer（协议固定）
                  </div>
                  <div className={HINT}>OpenAI 协议固定使用 Authorization: Bearer 鉴权</div>
                </div>
              ) : isCustom ? (
                <ProviderField
                  name="authStyle"
                  label="鉴权方式"
                  className="w-auto min-w-[200px] flex-1"
                  render={({ field, controlProps }) => (
                    <Select
                      {...controlProps}
                      aria-label="鉴权方式"
                      value={field.value as string}
                      onValueChange={(v) => field.onChange(v ?? 'api_key')}
                      options={[
                        { value: 'api_key', label: '请求头密钥（x-api-key）' },
                        { value: 'auth_token', label: '令牌鉴权（Bearer）' },
                      ]}
                    />
                  )}
                />
              ) : null}
            </div>
          )}

          {showBaseUrl && (
            <>
              <div className="mb-3.5 flex flex-wrap items-start gap-3">
                <div className="min-w-[240px] flex-[2]">
                  {isMinimax && (
                    <div className="mb-2 flex flex-wrap items-center gap-1.5" role="group" aria-label="MiniMax 站点">
                      {MINIMAX_REGIONS.map((region) => {
                        const active = region.url.includes('minimaxi') ? isMinimaxCn : isMinimaxGlobal
                        return (
                          <button
                            key={region.url}
                            type="button"
                            aria-pressed={active}
                            onClick={() => form.setValue('baseUrl', region.url, { shouldDirty: true, shouldValidate: isSubmitted })}
                            className={
                              active
                                ? 'h-[var(--cds-h-control--xs)] cursor-pointer rounded-cds border-0 bg-[var(--cds-tint-interact)] px-2.5 text-footnote font-medium text-[var(--cds-interact-text)] shadow-[inset_0_0_0_1px_var(--cds-interact)] outline-none'
                                : 'h-[var(--cds-h-control--xs)] cursor-pointer rounded-cds border-0 bg-[var(--cds-surface-3)] px-2.5 text-footnote font-medium text-[var(--cds-text-secondary)] outline-none'
                            }
                          >
                            {region.label}
                          </button>
                        )
                      })}
                    </div>
                  )}
                  <ProviderField
                    name="baseUrl"
                    label="接口地址"
                    render={({ field, controlProps }) => (
                      <Input
                        {...controlProps}
                        style={{ fontFamily: MONO }}
                        name={field.name}
                        value={field.value as string}
                        onValueChange={field.onChange}
                        onBlur={field.onBlur}
                        placeholder={
                          template === 'bailian-payg'
                            ? 'https://dashscope.aliyuncs.com/apps/anthropic'
                            : isMinimax
                              ? 'https://api.minimaxi.com/anthropic'
                              : template === 'ollama'
                                ? 'http://localhost:11434'
                                : template === 'vllm'
                                  ? 'http://localhost:8000/v1'
                                  : template === 'qwen-openai'
                                    ? 'https://dashscope.aliyuncs.com/compatible-mode/v1'
                                    : template === 'deepseek-openai'
                                      ? 'https://api.deepseek.com/v1'
                                      : apiProtocol === 'google-generative-ai'
                                        ? 'https://generativelanguage.googleapis.com'
                                        : isLockedBearer
                                          ? 'https://api.example.com/v1'
                                          : 'https://api.example.com/anthropic'
                        }
                      />
                    )}
                  />
                </div>
              </div>
              {isMinimax && (
                <div className={`${HINT} mb-3.5 leading-normal`}>
                  按量计费 API Key 与 M Plan 订阅套餐密钥互不通用，国内站（api.minimaxi.com）与国际站（api.minimax.io）账号及密钥亦相互独立。
                </div>
              )}
            </>
          )}

          <ProviderModelList
            models={models}
            onModelsChange={setModels}
            editAllModelFields={editAllModelFields}
            showFetchModels={showFetchModels}
            fetching={fetching}
            fetchMsg={fetchMsg}
            onFetch={fetchModels}
            listError={modelsError}
            listErrorId={modelsErrorId}
          />

          {/* 单价覆写与计费预览（可折叠，遵循 CDS 2.0 单闭合边框与 grid-collapse 契约） */}
          <ProviderPricingPanel
            template={template}
            models={models}
            modelPricing={modelPricing}
            setModelPricing={setModelPricing}
            defaultOpen={Boolean(editing?.model_pricing && Object.keys(editing.model_pricing).length > 0)}
          />

          {error && (
            <Alert tone="error" showIcon className="my-2">
              {error}
            </Alert>
          )}
        </Form>
      </div>
    </ConfirmationDialog>
  )
}
