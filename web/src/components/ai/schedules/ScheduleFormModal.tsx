// 定时巡检任务创建/编辑模态框：周期预设与 5 段 Cron 双向编辑、防抖触发预览、Prompt 与企微投递配置、高级参数折叠。
// 表单：react-hook-form + zod（规则在 lib/scheduleModel.ts），校验只在点「创建 / 保存」时做，错误显示在字段下方；接口失败仍在底部横幅。
import { useEffect, useMemo, useState } from 'react'
import type { ReactElement } from 'react'
import { Link } from 'react-router-dom'
import { ChevronRight, Undo2 } from 'lucide-react'
import type { FieldPath } from 'react-hook-form'
import { isReadonly } from '../../../api/auth'
import { useOptionalAuth } from '../../../context/AuthContext'
import { listAiProviders } from '../../../api/ai'
import type { AiModel, AiProvider, Effort } from '../../../api/ai'
import { isPlatformPolicyAdmin } from '../../../features/zhiwei/settings/quotaUtils'
import {
  createAgentSchedule,
  previewScheduleCron,
  resetBuiltinSchedule,
  updateAgentSchedule,
} from '../../../api/aiSchedules'
import type { AgentScheduleView, ScheduleNotifyMode, WeComTargetView } from '../../../api/aiSchedules'
import { useApi } from '../../../hooks/useApi'
import { useDebouncedValue } from '../../../hooks/useDebouncedValue'
import { EFFORT_LABEL, EFFORTS } from '../../../lib/effortLevels'
import {
  CADENCE_PRESET_OPTIONS,
  COMMON_TIMEZONES,
  WEEKDAY_OPTIONS,
  buildSchedulePayload,
  cadenceToCron,
  describeCronCn,
  formatScheduleTimestamp,
  scheduleFormSchema,
  scheduleFormValuesOf,
  validateCronExpr,
} from '../../../lib/scheduleModel'
import type { CadencePreset, ScheduleCadenceConfig, ScheduleFormValues } from '../../../lib/scheduleModel'
import {
  CdsButton,
  ConfirmationDialog,
  Mono,
  ReadonlyDisabled,
  SegmentedControl,
  useCdsConfirm,
} from '../../ui'
import { Combobox } from '../../ui/combobox'
import { FieldError } from '../../ui/field'
import { Form, FormField, useZodForm } from '../../ui/form'
import type { FormFieldProps } from '../../ui/form'
import { Input } from '../../ui/input'
import { NumberInput } from '../../ui/number-input'
import { Select } from '../../ui/select'
import { Switch } from '../../ui/switch'
import { Textarea } from '../../ui/textarea'
import { useMessage } from '../../ui/use-message'

export interface ScheduleFormModalProps {
  open: boolean
  editing: AgentScheduleView | null
  providers: AiProvider[]
  wecomTargets: WeComTargetView[]
  onClose: () => void
  onSaved: (saved: AgentScheduleView) => void
}

const ScheduleField = FormField as <N extends FieldPath<ScheduleFormValues>>(
  props: FormFieldProps<ScheduleFormValues, N>,
) => ReactElement

const HOUR_OPTIONS = Array.from({ length: 24 }, (_, h) => ({
  value: h,
  label: `${String(h).padStart(2, '0')} 时`,
}))

const MINUTE_OPTIONS = Array.from({ length: 60 }, (_, m) => ({
  value: m,
  label: `${String(m).padStart(2, '0')} 分`,
}))

const fieldLabelStyle: React.CSSProperties = {
  fontSize: 12,
  fontWeight: 500,
  color: 'var(--cds-text-secondary)',
  marginBottom: 5,
}

const modelEfforts = (m?: AiModel): Effort[] =>
  m && m.effort_levels && m.effort_levels.length > 0 ? m.effort_levels : EFFORTS

export function ScheduleFormModal({
  open,
  editing,
  providers,
  wecomTargets,
  onClose,
  onSaved,
}: ScheduleFormModalProps) {
  const auth = useOptionalAuth()
  const readonly = auth?.me ? !auth.canAccess('agent.schedule.write', { scopeLevel: 'platform' }) : isReadonly()
  const message = useMessage()
  const confirm = useCdsConfirm()

  const form = useZodForm(scheduleFormSchema, {
    // 与迁移前一致：只在点「创建 / 保存」时校验；提交后由 reValidateMode: 'onChange' 随输入重校验
    mode: 'onSubmit',
    defaultValues: scheduleFormValuesOf(editing),
  })
  const values = form.watch()
  const { cadence, timezone, notifyMode, modelId, effort } = values
  // React Compiler：useMemo 依赖里的值要来自独立订阅，而不是 watch() 整体对象的解构
  const providerId = form.watch('providerId')
  const [advancedOpen, setAdvancedOpen] = useState<boolean>(() =>
    Boolean(
      editing &&
        (editing.provider_id ||
          editing.model_id ||
          editing.effort ||
          (editing.max_turns && editing.max_turns !== 50) ||
          (editing.timeout_minutes && editing.timeout_minutes !== 10)),
    ),
  )
  const [submitting, setSubmitting] = useState(false)
  const [resetting, setResetting] = useState(false)
  // 只放接口失败：字段校验错误显示在字段下方
  const [error, setError] = useState<string | null>(null)
  const canManagePlatform = auth?.me
    ? isPlatformPolicyAdmin(auth.me.platform_permissions, auth.isSuperAdmin)
    : !readonly
  const [managedPlatformProviders, setManagedPlatformProviders] = useState<AiProvider[] | null>(null)

  const { isSubmitted, errors } = form.formState
  const setValue = <K extends keyof ScheduleFormValues>(name: K, v: ScheduleFormValues[K]) =>
    // shortcut: RHF 的 PathValue 泛型在 K 为联合键时推不出，值类型由外层签名 ScheduleFormValues[K] 保证
    form.setValue(name, v as never, { shouldDirty: true, shouldValidate: isSubmitted })

  useEffect(() => {
    if (!open || !canManagePlatform) return
    let alive = true
    listAiProviders({ scope: 'platform', view: 'manage' })
      .then((res) => {
        if (alive) setManagedPlatformProviders(res.providers ?? [])
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [open, canManagePlatform])

  const selectableProviders = useMemo(
    () =>
      (managedPlatformProviders ?? providers).filter(
        (p) => p.enabled && (p.owner_scope || 'platform') === 'platform' && (p.models ?? []).length > 0,
      ),
    [managedPlatformProviders, providers],
  )
  const providerOptions = useMemo(() => {
    const base = selectableProviders.map((p) => ({ value: p.id, label: p.name }))
    if (providerId && !selectableProviders.some((p) => p.id === providerId)) {
      base.push({ value: providerId, label: `${providerId}（当前不可用/非平台供应商）` })
    }
    return base
  }, [selectableProviders, providerId])

  const effectiveCron = cadenceToCron(cadence)
  const localValidation = useMemo(() => validateCronExpr(effectiveCron), [effectiveCron])
  const debouncedCron = useDebouncedValue(effectiveCron, 350)
  const debouncedTz = useDebouncedValue(timezone, 350)
  const previewEnabled =
    open &&
    localValidation.valid &&
    Boolean(debouncedCron.trim()) &&
    effectiveCron === debouncedCron &&
    timezone === debouncedTz
  const previewQ = useApi(
    () => previewScheduleCron({ cron: debouncedCron, timezone: debouncedTz, count: 3 }),
    [debouncedCron, debouncedTz],
    { enabled: previewEnabled, resetKey: `${debouncedCron}/${debouncedTz}` },
  )
  const preview = previewQ.data
  const previewLoading = previewQ.loading
  const previewError = previewQ.error || (preview && !preview.valid ? 'Cron 表达式无效或不支持' : null)

  const timezoneOptions = useMemo(() => {
    const hasCurrent = COMMON_TIMEZONES.some((t) => t.value === timezone)
    return hasCurrent
      ? [...COMMON_TIMEZONES]
      : [{ value: timezone, label: timezone }, ...COMMON_TIMEZONES]
  }, [timezone])

  const selectedProvider =
    selectableProviders.find((p) => p.id === providerId) ?? providers.find((p) => p.id === providerId)
  const selectedModel = selectedProvider?.models.find((m) => m.id === modelId)
  const availableEfforts = modelEfforts(selectedModel)

  const setCadence = (patch: Partial<ScheduleCadenceConfig>) => setValue('cadence', { ...cadence, ...patch })

  const handlePresetChange = (nextPreset: CadencePreset) => {
    if (nextPreset === 'custom') {
      setValue('cadence', { ...cadence, preset: 'custom', customCron: cadenceToCron(cadence) || '0 9 * * *' })
    } else {
      setValue('cadence', { ...cadence, preset: nextPreset })
    }
  }

  const handleNotifyModeChange = (next: ScheduleNotifyMode) => {
    setValue('notifyMode', next)
    if (next === 'agent_tool') {
      setValue('allowWecomTool', true)
    } else if (next === 'off') {
      setValue('allowWecomTool', false)
    }
  }

  const handleResetBuiltin = () => {
    if (!editing?.builtin || readonly) return
    confirm({
      title: '恢复内置巡检默认配置？',
      description: '将覆盖当前表单中的内置任务 Prompt、调度周期与推送策略，恢复为平台默认模板。',
      confirmLabel: '恢复默认',
      cancelLabel: '取消',
      onConfirm: async () => {
        setResetting(true)
        try {
          const reset = await resetBuiltinSchedule(editing.id)
          form.reset(scheduleFormValuesOf(reset))
          setError(null)
          message.success('已恢复内置默认配置')
          onSaved(reset)
        } catch (e) {
          message.error('恢复失败：' + (e as Error).message)
        } finally {
          setResetting(false)
        }
      },
    })
  }

  const onSubmit = async (v: ScheduleFormValues) => {
    if (readonly || submitting) return
    setSubmitting(true)
    setError(null)
    try {
      const payload = buildSchedulePayload(v)
      const saved = editing
        ? await updateAgentSchedule(editing.id, payload)
        : await createAgentSchedule(payload)
      message.success(editing ? '定时任务已更新' : '定时任务已创建')
      onSaved(saved)
      onClose()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setSubmitting(false)
    }
  }

  const cadenceError = errors.cadence?.message

  return (
    <ConfirmationDialog
      open={open}
      onClose={onClose}
      onConfirm={() => form.handleSubmit(onSubmit)()}
      size="lg"
      title={editing ? `编辑定时任务：${editing.name}` : '新建定时任务'}
      confirmLabel={editing ? '保存修改' : '创建任务'}
      cancelLabel="取消"
      confirmLoading={submitting}
      confirmDisabled={readonly || !localValidation.valid}
    >
      <ReadonlyDisabled>
        <Form form={form} onSubmit={onSubmit} className="gap-3.5 pt-1">
          {/* 基本信息 */}
          <div style={{ display: 'grid', gridTemplateColumns: '1fr auto', gap: 12, alignItems: 'start' }}>
            <ScheduleField
              name="name"
              label={<span style={{ ...fieldLabelStyle, marginBottom: 0 }}>任务名称</span>}
              render={({ field, controlProps }) => (
                <Input
                  {...controlProps}
                  name={field.name}
                  value={field.value as string}
                  maxLength={80}
                  onValueChange={field.onChange}
                  onBlur={field.onBlur}
                  placeholder="例如：每日早间集群健康巡检"
                />
              )}
            />
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, height: 32, marginTop: 20 }}>
              <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>启用调度</span>
              <Switch
                aria-label="启用调度"
                checked={values.enabled}
                onCheckedChange={(v) => setValue('enabled', v)}
              />
            </div>
          </div>

          <ScheduleField
            name="description"
            label={<span style={{ ...fieldLabelStyle, marginBottom: 0 }}>任务说明（可选）</span>}
            render={({ field, controlProps }) => (
              <Input
                {...controlProps}
                name={field.name}
                value={field.value as string}
                maxLength={200}
                onValueChange={field.onChange}
                onBlur={field.onBlur}
                placeholder="简述巡检范围与关注重点，便于列表识别"
              />
            )}
          />

          {/* 调度周期与 Cron */}
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div style={fieldLabelStyle}>执行频率</div>
            <SegmentedControl<CadencePreset>
              block
              size="sm"
              value={cadence.preset}
              options={[...CADENCE_PRESET_OPTIONS]}
              onChange={handlePresetChange}
            />

            <div style={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 8 }}>
              {cadence.preset === 'hourly' && (
                <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>每小时第</span>
              )}
              {cadence.preset === 'weekdays' && (
                <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>周一至周五</span>
              )}
              {cadence.preset === 'weekly' && (
                <div style={{ width: 104 }}>
                  <Select<number>
                    aria-label="星期"
                    value={cadence.weekday}
                    options={[...WEEKDAY_OPTIONS]}
                    onValueChange={(weekday) => weekday !== null && setCadence({ weekday })}
                  />
                </div>
              )}

              {(cadence.preset === 'daily' || cadence.preset === 'weekdays' || cadence.preset === 'weekly') && (
                <div style={{ width: 96 }}>
                  <Select<number>
                    aria-label="小时"
                    value={cadence.hour}
                    options={HOUR_OPTIONS}
                    onValueChange={(hour) => hour !== null && setCadence({ hour })}
                  />
                </div>
              )}

              {cadence.preset !== 'custom' && (
                <div style={{ width: 96 }}>
                  <Select<number>
                    aria-label="分钟"
                    value={cadence.minute}
                    options={MINUTE_OPTIONS}
                    onValueChange={(minute) => minute !== null && setCadence({ minute })}
                  />
                </div>
              )}

              {cadence.preset === 'custom' && (
                <div style={{ flex: '1 1 220px' }}>
                  <Input
                    aria-label="Cron 表达式"
                    value={cadence.customCron}
                    onValueChange={(customCron) => setCadence({ customCron })}
                    placeholder="5 段 Cron，如 */30 * * * * 或 0 9 * * 1-5"
                    status={!localValidation.valid ? 'error' : undefined}
                    style={{ fontFamily: 'var(--cds-font-mono)' }}
                  />
                </div>
              )}

              <div style={{ flex: '1 1 220px', minWidth: 200 }}>
                <Combobox
                  aria-label="时区"
                  value={timezone}
                  options={timezoneOptions}
                  onValueChange={(tz) => tz !== null && setValue('timezone', String(tz))}
                />
              </div>
            </div>

            <div className="ai-sched-preview-box">
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
                <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-primary)' }}>
                  {localValidation.valid ? describeCronCn(effectiveCron) : localValidation.error}
                </span>
                <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{effectiveCron || '—'}</Mono>
              </div>
              {localValidation.valid && (
                <div className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                  {previewLoading || effectiveCron !== debouncedCron || timezone !== debouncedTz
                    ? '正在计算最近触发时间…'
                    : previewError
                      ? `预览异常：${previewError}`
                      : preview?.next_runs?.length
                        ? `接下来 3 次触发：${preview.next_runs.map((t) => formatScheduleTimestamp(t, preview.timezone || timezone)).join('  ·  ')}`
                        : '暂无未来触发时间'}
                </div>
              )}
            </div>
            {/* 提交按钮在 Cron 无效时已禁用，这里只兜底「绕过禁用」的提交路径 */}
            <FieldError>{cadenceError}</FieldError>
          </div>

          {/* Prompt 指令 */}
          <div>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 5 }}>
              <span style={{ ...fieldLabelStyle, marginBottom: 0 }}>巡检 Prompt 指令</span>
              {editing?.builtin && (
                <CdsButton
                  size="xs"
                  variant="ghost"
                  icon={<Undo2 size="1em" />}
                  disabled={readonly || undefined}
                  loading={resetting}
                  onClick={handleResetBuiltin}
                >
                  恢复内置默认
                </CdsButton>
              )}
            </div>
            <ScheduleField
              name="prompt"
              render={({ field, controlProps }) => (
                <Textarea
                  {...controlProps}
                  aria-label="巡检 Prompt 指令"
                  name={field.name}
                  rows={6}
                  value={field.value as string}
                  onChange={(e) => field.onChange(e.target.value)}
                  onBlur={field.onBlur}
                  placeholder="描述 AI 定时执行的具体巡检步骤、输出格式与重点关注对象…"
                />
              )}
            />
          </div>

          {/* HTML 报告与企微推送配置 */}
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10 }}>
              <div>
                <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-primary)' }}>生成离线 HTML 报告</div>
                <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                  将 Markdown 与巡检快照编译为单文件离线交互报告，支持控制台内嵌预览与企微附件发送
                </div>
              </div>
              <Switch
                aria-label="生成离线 HTML 报告"
                checked={values.generateHtmlReport}
                onCheckedChange={(v) => setValue('generateHtmlReport', v)}
              />
            </div>

            <div>
              <div style={fieldLabelStyle}>企微推送方式</div>
              <SegmentedControl<ScheduleNotifyMode>
                block
                size="sm"
                value={notifyMode}
                onChange={handleNotifyModeChange}
                options={[
                  { value: 'auto_report', label: '自动推送报告' },
                  { value: 'agent_tool', label: 'Agent 按需调用' },
                  { value: 'off', label: '仅控制台留存' },
                ]}
              />
            </div>

            {notifyMode !== 'off' && (
              <div>
                <div style={fieldLabelStyle}>目标企业微信群机器人</div>
                {wecomTargets.length === 0 ? (
                  <div className="ai-sched-warn-banner">
                    <span>尚未配置企业微信机器人 Webhook，任务执行后无法推送企微消息。</span>
                    <Link to="/settings" onClick={onClose} className="cds-link [--cds-link-color:var(--cds-interact-text)] [--cds-link-hover-color:var(--cds-interact-hover)]" style={{ fontWeight: 500 }}>
                      前往平台设置配置 →
                    </Link>
                  </div>
                ) : (
                  <Combobox
                    multiple
                    allowClear
                    aria-label="目标企业微信群机器人"
                    placeholder="留空表示发送至全部已配置企业微信群"
                    value={values.wecomTargets}
                    onValueChange={(ids) => setValue('wecomTargets', ids.map(String))}
                    options={wecomTargets.map((t) => ({
                      value: t.id,
                      label: `${t.remark || t.id} (${t.masked_url})`,
                    }))}
                  />
                )}
              </div>
            )}

            {notifyMode === 'auto_report' && (
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10 }}>
                <div>
                  <div style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-primary)' }}>允许 Agent 主动调用企微通知工具</div>
                  <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                    开启后 Agent 可在巡检过程中调用 send_wecom_notification 补充发送即时告警（与结束自动报告互斥内容）
                  </div>
                </div>
                <Switch
                  aria-label="允许 Agent 主动调用企微通知工具"
                  checked={values.allowWecomTool}
                  onCheckedChange={(v) => setValue('allowWecomTool', v)}
                />
              </div>
            )}

            {notifyMode === 'agent_tool' && (
              <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                已自动授予 <Mono>send_wecom_notification</Mono> 权限，单次巡检上限 5 次调用。
              </div>
            )}
          </div>

          {/* 高级参数覆盖（.cds-grid-collapse） */}
          <div>
            <button
              type="button"
              aria-expanded={advancedOpen}
              onClick={() => setAdvancedOpen((v) => !v)}
              style={{
                border: 'none',
                background: 'transparent',
                padding: 0,
                cursor: 'pointer',
                display: 'inline-flex',
                alignItems: 'center',
                gap: 6,
                fontSize: 12,
                fontWeight: 500,
                color: 'var(--cds-text-secondary)',
                fontFamily: 'inherit',
              }}
            >
              <ChevronRight
                size={10}
                style={{
                  transform: advancedOpen ? 'rotate(90deg)' : 'rotate(0deg)',
                  transition: 'transform var(--cds-dur-snap) var(--cds-ease-swift)',
                }}
              />
              <span>高级参数覆盖（模型 / 最大轮次 / 超时时长）</span>
            </button>

            <div className="cds-grid-collapse" data-open={advancedOpen ? 'true' : 'false'}>
              <div className="cds-grid-collapse-inner">
                <div style={{ paddingTop: 10, display: 'flex', flexDirection: 'column', gap: 10 }}>
                  <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10 }}>
                    <div>
                      <div style={fieldLabelStyle}>供应商覆盖</div>
                      <Select
                        allowClear
                        aria-label="供应商覆盖"
                        placeholder="跟随系统巡检默认模型"
                        value={providerId || null}
                        onValueChange={(v) => {
                          const pid = v ?? ''
                          setValue('providerId', pid)
                          const nextP = selectableProviders.find((x) => x.id === pid)
                          const nextM = nextP?.models[0]
                          setValue('modelId', nextM?.id ?? '')
                          if (!pid) setValue('effort', '')
                        }}
                        options={providerOptions}
                      />
                    </div>
                    <div>
                      <div style={fieldLabelStyle}>模型覆盖</div>
                      <Select
                        allowClear
                        aria-label="模型覆盖"
                        placeholder="跟随默认模型"
                        disabled={!providerId || undefined}
                        value={modelId || null}
                        onValueChange={(v) => setValue('modelId', v ?? '')}
                        options={(selectedProvider?.models ?? []).map((m) => ({
                          value: m.id,
                          label: m.label || m.id,
                        }))}
                      />
                    </div>
                  </div>

                  {providerId && (
                    <div>
                      <div style={fieldLabelStyle}>思考强度覆盖</div>
                      <SegmentedControl<string>
                        size="sm"
                        value={effort}
                        onChange={(v) => setValue('effort', v)}
                        options={[
                          { value: '', label: '跟随默认' },
                          ...EFFORTS.map((ef) => ({
                            value: ef,
                            label: EFFORT_LABEL[ef],
                            disabled: selectedModel ? !availableEfforts.includes(ef) : false,
                          })),
                        ]}
                      />
                    </div>
                  )}

                  <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10 }}>
                    <div>
                      <div style={fieldLabelStyle}>最大轮次 (max_turns)</div>
                      <NumberInput
                        aria-label="最大轮次 (max_turns)"
                        min={1}
                        max={100}
                        value={values.maxTurns}
                        onChange={(v) => setValue('maxTurns', typeof v === 'number' ? v : 50)}
                      />
                    </div>
                    <div>
                      <div style={fieldLabelStyle}>超时时长（分钟）</div>
                      <NumberInput
                        aria-label="超时时长（分钟）"
                        min={1}
                        max={120}
                        value={values.timeoutMinutes}
                        onChange={(v) => setValue('timeoutMinutes', typeof v === 'number' ? v : 10)}
                      />
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </div>

          {error && (
            <div
              role="alert"
              style={{
                padding: '8px 12px',
                borderRadius: 8,
                background: 'var(--cds-tint-error)',
                color: 'var(--cds-error)',
                fontSize: 12,
                lineHeight: 1.5,
              }}
            >
              {error}
            </div>
          )}
        </Form>
      </ReadonlyDisabled>
    </ConfirmationDialog>
  )
}
