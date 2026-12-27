import { useEffect, useRef, useState, type CSSProperties, type ReactElement, type ReactNode } from 'react'
import { useController, useFormContext, useWatch, type FieldPath } from 'react-hook-form'
import { ChevronRight, Plus, Trash2 } from 'lucide-react'
import {
  getMonitorSLASettings,
  updateMonitorSLASettings,
  type MonitorSLASettings,
  type ServiceRouteMapping,
} from '../../api/monitor'
import { CdsButton, Loading, Mono } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Form, FormField, useZodForm, type FormFieldProps } from '../../components/ui/form'
import { errorMessageOf } from '../../components/ui/form-model'
import { Input } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Switch } from '../../components/ui/switch'
import { useMessage } from '../../components/ui/use-message'
import { slaSettingsSaveFeedback } from '../../lib/slaAlertPresentation'
import {
  applyPresetToDraft,
  DEFAULT_LATENCY_EXEMPT_PATHS,
  DEFAULT_WS_PATHS,
  detectActivePreset,
  formatErrorRateHint,
  formatLatencyGainHint,
  settingsToDraft,
  SLA_PRESETS,
  validateAndBuildSettings,
  type SlaSettingsDraft,
} from '../../lib/slaSettingsModel'
import { SlaPathFilterSection } from './SlaPathFilterSection'
import { ADVANCED_FIELDS, slaSettingsSchema } from './slaSettingsForm'

export interface SlaSettingsDrawerProps {
  onClose: () => void
  onSaved: () => void
}

const FORM_ID = 'sla-settings-form'

const sectionStyle: CSSProperties = {
  background: 'var(--cds-surface-3)',
  borderRadius: 8,
  padding: '14px 16px',
  marginBottom: 14,
}

const SlaField = FormField as <N extends FieldPath<SlaSettingsDraft>>(props: FormFieldProps<SlaSettingsDraft, N>) => ReactElement

type NumKey = { [K in keyof SlaSettingsDraft]: SlaSettingsDraft[K] extends number | null ? K : never }[keyof SlaSettingsDraft]
type BoolKey = { [K in keyof SlaSettingsDraft]: SlaSettingsDraft[K] extends boolean ? K : never }[keyof SlaSettingsDraft]

function SwitchField({ name, label }: { name: BoolKey; label: string }) {
  const { field } = useController<SlaSettingsDraft, BoolKey>({ name })
  return <Switch aria-label={label} checked={Boolean(field.value)} onCheckedChange={field.onChange} />
}

/** 数字字段：标签、输入框、实时提示、错误文案（出错在字段下面）。enabledBy 指向所属规则的开关，关闭时禁用输入框 */
function NumField({
  name,
  label,
  min,
  max,
  step,
  prefix,
  suffix,
  hint,
  enabledBy,
}: {
  name: NumKey
  label: string
  min: number
  max: number
  step?: number
  prefix?: string
  suffix: string
  hint?: (v: number | null) => string
  enabledBy?: BoolKey
}) {
  const { control } = useFormContext<SlaSettingsDraft>()
  const value = useWatch({ control, name }) as number | null
  const gate = useWatch({ control, name: enabledBy ?? 'alertEnabled' })
  const active = enabledBy ? Boolean(gate) : true
  return (
    <SlaField
      name={name}
      label={<span className="text-footnote font-medium text-[var(--cds-text-secondary)]">{label}</span>}
      description={hint ? <span className="tabular-nums">{hint(value)}</span> : undefined}
      render={({ field, controlProps }) => (
        <NumberInput
          {...controlProps}
          value={field.value}
          onChange={field.onChange}
          onBlur={field.onBlur}
          min={min}
          max={max}
          step={step}
          prefix={prefix}
          suffix={suffix}
          disabled={!active}
        />
      )}
    />
  )
}

/** 一条规则的卡片：标题 + 说明 + 总开关，下面放字段 */
function RuleSection({ title, hint, switchName, children }: { title: string; hint: ReactNode; switchName: BoolKey; children: ReactNode }) {
  return (
    <div style={sectionStyle}>
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 10 }}>
        <div>
          <div style={{ fontSize: 13, fontWeight: 600 }}>{title}</div>
          <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>{hint}</div>
        </div>
        <SwitchField name={switchName} label={title} />
      </div>
      {children}
    </div>
  )
}

const grid = (cols: string, extra?: CSSProperties): CSSProperties => ({ display: 'grid', gridTemplateColumns: cols, gap: 10, alignItems: 'start', ...extra })

function SettingsFormBody({
  draft,
  baseSettings,
  onSave,
}: {
  draft: SlaSettingsDraft
  baseSettings: MonitorSLASettings
  onSave: (values: SlaSettingsDraft) => void
}) {
  const formRef = useRef<HTMLDivElement>(null)
  const [advancedOpen, setAdvancedOpen] = useState(false)
  const form = useZodForm(slaSettingsSchema, {
    defaultValues: draft,
    mode: 'onSubmit',
    shouldFocusError: false,
  })
  const values = useWatch({ control: form.control }) as SlaSettingsDraft
  const { submitCount, isSubmitted, errors } = form.formState

  // 提交过一次之后，任何字段变化都整表重校验：跨字段的规则（P1 不能低于 P2、长窗口 ≥ 2 倍短窗口）改完一边另一边的错误才会跟着消失
  useEffect(() => {
    if (isSubmitted) void form.trigger()
  }, [values, isSubmitted, form])
  // 出错后聚焦首个出错控件（NumberInput 没有 ref 出口，RHF 默认聚焦会跳过它）；折叠区里有错时先展开
  useEffect(() => {
    if (submitCount > 0) formRef.current?.querySelector<HTMLElement>(':is(input, button, textarea)[aria-invalid="true"]:not([inert] *)')?.focus()
  }, [submitCount])

  const activePreset = detectActivePreset(values)
  const setField = <K extends keyof SlaSettingsDraft>(key: K, value: SlaSettingsDraft[K]) => form.setValue(key, value as never, { shouldDirty: true })
  const mappings: ServiceRouteMapping[] = values.serviceMappings ?? []
  const setMappings = (next: ServiceRouteMapping[]) => setField('serviceMappings', next)
  const patchMapping = (idx: number, patch: Partial<ServiceRouteMapping>) =>
    setMappings(mappings.map((row, j) => (j === idx ? { ...row, ...patch } : row)))
  const listError = (key: 'websocketPaths' | 'ignoredPaths' | 'latencyExemptPaths') => errorMessageOf(errors[key])

  return (
    <div ref={formRef}>
    <Form
      id={FORM_ID}
      form={form}
      className="gap-0"
      onSubmit={(v) => onSave(v as SlaSettingsDraft)}
      onInvalid={(errs) => {
        if (ADVANCED_FIELDS.some((k) => errs[k])) setAdvancedOpen(true)
      }}
      // 回车只用来在输入框里确认 / 添加，不提交整张配置（保存会热生效，迁移前回车也不会保存）
      onKeyDown={(e) => {
        if (e.key === 'Enter' && (e.target as HTMLElement).tagName === 'INPUT') e.preventDefault()
      }}
    >
      {baseSettings.persistence_warning && (
        <Alert tone="warning" showIcon title={baseSettings.persistence_warning} style={{ marginBottom: 14 }} />
      )}

      <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', lineHeight: 1.6, marginBottom: 14 }}>
        规则阈值、评估窗口、延迟豁免路径与微服务路由映射均持久化至 <Mono>ConfigMap/kubea-runtime-state</Mono>
        ，保存后立即热生效。P1 / P2 告警联动 AI 自动分诊与发布核查，P3 告警仅发通知。
      </div>

      {/* 顶部总开关与灵敏度预设 */}
      <div style={sectionStyle}>
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 12 }}>
          <div>
            <div style={{ fontSize: 13, fontWeight: 600 }}>告警巡检总开关与灵敏度预设</div>
            <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>
              一键切换「严格 / 均衡 / 宽松」阈值模板，也可在下方微调各规则参数
            </div>
          </div>
          <SwitchField name="alertEnabled" label="告警巡检总开关" />
        </div>

        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10, flexWrap: 'wrap' }}>
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8 }}>
            {SLA_PRESETS.map((preset) => (
              <CdsButton
                key={preset.id}
                size="xs"
                variant={activePreset === preset.id ? 'tinted' : 'secondary'}
                onClick={() => form.reset(applyPresetToDraft(form.getValues() as SlaSettingsDraft, preset.id), { keepIsSubmitted: true, keepSubmitCount: true })}
              >
                {preset.label}
              </CdsButton>
            ))}
          </div>
          {activePreset === 'custom' ? (
            <Tag size="sm">当前：自定义参数</Tag>
          ) : (
            <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              {SLA_PRESETS.find((p) => p.id === activePreset)?.description}
            </span>
          )}
        </div>
      </div>

      {/* 1. 5xx 服务端异常规则 */}
      <RuleSection
        title="1. 5xx 服务端异常（P1 / P2）"
        hint={<>统计 <Mono>500–599</Mono> 服务端错误占比，接口命中后自动收敛服务级告警并联动 AI 分诊</>}
        switchName="error5xxEnabled"
      >
        <div style={grid('repeat(3, minmax(0, 1fr))')}>
          <NumField name="error5xxRateP2Pct" label="P2 警告错误率阈值" min={0.01} max={100} step={0.5} prefix=">" suffix="%" hint={formatErrorRateHint} enabledBy="error5xxEnabled" />
          <NumField name="error5xxRateP1Pct" label="P1 严重错误率阈值" min={0.01} max={100} step={0.5} prefix=">" suffix="%" hint={formatErrorRateHint} enabledBy="error5xxEnabled" />
          <NumField name="error5xxMinCount" label="最小 5xx 失败次数" min={1} max={100000} suffix="次" hint={() => '低于该失败次数不告警'} enabledBy="error5xxEnabled" />
        </div>
      </RuleSection>

      {/* 2. P95 延迟劣化规则 */}
      <RuleSection
        title="2. P95 延迟劣化（P1 / P2）"
        hint="评估短窗 P95 同时对比长窗基线与昨日同窗涨幅，并需满足最低 P95 门槛与最小绝对增量"
        switchName="latencyEnabled"
      >
        <div style={grid('repeat(2, minmax(0, 1fr))', { marginBottom: 10 })}>
          <NumField name="latencyIncreaseP2Pct" label="P2 延迟涨幅阈值" min={10} max={1000} step={10} prefix="+" suffix="%" hint={formatLatencyGainHint} enabledBy="latencyEnabled" />
          <NumField name="latencyIncreaseP1Pct" label="P1 严重涨幅阈值" min={10} max={2000} step={10} prefix="+" suffix="%" hint={formatLatencyGainHint} enabledBy="latencyEnabled" />
        </div>
        <div style={grid('repeat(3, minmax(0, 1fr))')}>
          <NumField name="latencyMinP95Ms" label="最低 P95 触发门槛" min={100} max={60000} step={100} suffix="ms" enabledBy="latencyEnabled" />
          <NumField name="latencyMinDeltaMs" label="最小绝对耗时增量" min={0} max={60000} step={100} suffix="ms" enabledBy="latencyEnabled" />
          <NumField name="latencyP1FloorMs" label="P1 绝对耗时底线" min={0} max={120000} step={500} suffix="ms" enabledBy="latencyEnabled" />
        </div>
      </RuleSection>

      {/* 3. 慢请求客户端取消 499 */}
      <RuleSection
        title="3. 慢请求客户端取消 499（P3）"
        hint={<>仅当 <Mono>HTTP 499</Mono> 同时满足占比、最小请求耗时与最小取消次数三重门控时触发，屏蔽快速切页噪音</>}
        switchName="slowCancelEnabled"
      >
        <div style={grid('repeat(3, minmax(0, 1fr))')}>
          <NumField name="slowCancelRateP3Pct" label="慢取消占比阈值" min={0.01} max={100} step={0.5} prefix=">" suffix="%" hint={formatErrorRateHint} enabledBy="slowCancelEnabled" />
          <NumField name="slowCancelMinSeconds" label="最小请求耗时" min={0.5} max={120} step={0.5} suffix="秒" enabledBy="slowCancelEnabled" />
          <NumField name="slowCancelMinCount" label="最小慢取消次数" min={1} max={100000} suffix="次" enabledBy="slowCancelEnabled" />
        </div>
      </RuleSection>

      {/* 4. 客户端 4xx 异常 */}
      <RuleSection
        title="4. 客户端 4xx 异常（P3）"
        hint={<>监控异常鉴权失败、参数错误或上游拒绝风暴，可默认忽略常规 <Mono>404 Not Found</Mono></>}
        switchName="client4xxEnabled"
      >
        <div style={grid('minmax(0, 1fr) minmax(0, 1fr) auto')}>
          <NumField name="client4xxRateP3Pct" label="4xx 错误率阈值" min={0.01} max={100} step={0.5} prefix=">" suffix="%" hint={formatErrorRateHint} enabledBy="client4xxEnabled" />
          <NumField name="client4xxMinCount" label="最小 4xx 次数" min={1} max={100000} suffix="次" enabledBy="client4xxEnabled" />
          <div className="flex flex-col gap-1.5">
            <span className="text-footnote font-medium text-[var(--cds-text-secondary)]">忽略 404 状态码</span>
            <div style={{ height: 'var(--cds-h-control)', display: 'flex', alignItems: 'center' }}>
              <ClientIgnore404Switch />
            </div>
          </div>
        </div>
      </RuleSection>

      {/* 折叠区：高级防抖与对比窗口 */}
      <div style={sectionStyle}>
        <div
          role="button"
          tabIndex={0}
          aria-expanded={advancedOpen}
          aria-controls="sla-advanced-fields"
          onClick={() => setAdvancedOpen((v) => !v)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' || e.key === ' ') {
              e.preventDefault()
              setAdvancedOpen((v) => !v)
            }
          }}
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 8,
            cursor: 'pointer',
            userSelect: 'none',
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <ChevronRight
              size={13}
              style={{
                color: 'var(--cds-text-tertiary)',
                transform: advancedOpen ? 'rotate(90deg)' : 'rotate(0deg)',
                transition: 'transform 160ms var(--cds-ease-swift)',
              }}
            />
            <span style={{ fontSize: 13, fontWeight: 600 }}>高级防抖与对比窗口</span>
          </div>
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
            评估 {values.evalWindowMinutes ?? '—'}m · 基线 {values.longWindowMinutes ?? '—'}m · 最小样本{' '}
            {values.minRequests ?? '—'} · 触发/恢复 {values.sustainCycles ?? '—'}/{values.resolveCycles ?? '—'} 轮
          </Mono>
        </div>

        <div id="sla-advanced-fields" className="cds-grid-collapse" data-open={advancedOpen ? 'true' : 'false'} inert={!advancedOpen}>
          <div className="cds-grid-collapse-inner">
            <div
              style={{
                marginTop: 12,
                paddingTop: 12,
                borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
                ...grid('repeat(3, minmax(0, 1fr))'),
              }}
            >
              <NumField name="checkIntervalSeconds" label="巡检周期" min={10} max={600} suffix="秒" />
              <NumField name="evalWindowMinutes" label="评估短窗口" min={1} max={30} suffix="分" />
              <NumField name="longWindowMinutes" label="基线长窗口 (≥2×短窗)" min={5} max={1440} suffix="分" />
              <NumField name="yesterdayPadMinutes" label="昨日同窗容差" min={0} max={30} suffix="±分" />
              <NumField name="minRequests" label="短窗最小请求数" min={1} max={1000000} suffix="次" />
              <NumField name="longWindowMinRequests" label="长窗最小请求数" min={1} max={10000000} suffix="次" />
              <NumField name="sustainCycles" label="连续触发轮数" min={1} max={20} suffix="轮" />
              <NumField name="resolveCycles" label="连续恢复确认轮数" min={1} max={20} suffix="轮" />
              <NumField name="opsReleaseLookbackHours" label="发布变更回溯窗口" min={1} max={168} suffix="小时" />
            </div>
          </div>
        </div>
      </div>

      {/* 5. 全链路忽略与延迟豁免路径配置 */}
      <SlaPathFilterSection
        sectionStyle={sectionStyle}
        ignoreWebSocket={values.ignoreWebSocket}
        websocketPaths={values.websocketPaths}
        ignoredPaths={values.ignoredPaths}
        latencyExemptPaths={values.latencyExemptPaths}
        defaultWsPaths={DEFAULT_WS_PATHS}
        defaultLatencyExemptPaths={DEFAULT_LATENCY_EXEMPT_PATHS}
        errors={{
          websocketPaths: listError('websocketPaths'),
          ignoredPaths: listError('ignoredPaths'),
          latencyExemptPaths: listError('latencyExemptPaths'),
        }}
        onToggleWebSocket={(v) => setField('ignoreWebSocket', v)}
        onChangeWebSocketPaths={(paths) => setField('websocketPaths', paths)}
        onChangeIgnoredPaths={(paths) => setField('ignoredPaths', paths)}
        onChangeLatencyExemptPaths={(paths) => setField('latencyExemptPaths', paths)}
      />

      {/* 6. 自定义 URL 前缀到微服务映射 */}
      <div style={sectionStyle}>
        <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 4 }}>6. 自定义微服务路由前缀映射（最高优先级）</div>
        <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginBottom: 10 }}>
          默认自动从网关路由配置与 Nacos 实例 IP 归属微服务并反查 K8s Deployment；在此添加的前缀规则优先生效。
        </div>
        <div style={{ display: 'flex', flexDirection: 'column', gap: 8, marginBottom: 10 }}>
          {mappings.map((m, idx) => (
            <div key={idx} style={{ display: 'grid', gridTemplateColumns: 'minmax(0, 1fr) minmax(0, 1fr) minmax(0, 1fr) auto', gap: 8, alignItems: 'center' }}>
              <Input
                aria-label={`第 ${idx + 1} 行 URL 前缀`}
                placeholder="URL 前缀，如 /api/order"
                value={m.path_prefix}
                style={{ fontFamily: 'var(--font-anthropic-mono)' }}
                onChange={(e) => patchMapping(idx, { path_prefix: e.target.value })}
              />
              <Input
                aria-label={`第 ${idx + 1} 行微服务名`}
                placeholder="微服务名，如 order-service"
                value={m.service}
                style={{ fontFamily: 'var(--font-anthropic-mono)' }}
                onChange={(e) => patchMapping(idx, { service: e.target.value })}
              />
              <Input
                aria-label={`第 ${idx + 1} 行 Deployment`}
                placeholder="Deployment（可选）"
                value={m.deployment ?? ''}
                style={{ fontFamily: 'var(--font-anthropic-mono)' }}
                onChange={(e) => patchMapping(idx, { deployment: e.target.value })}
              />
              <CdsButton
                size="icon"
                aria-label={`删除第 ${idx + 1} 行路由映射`}
                icon={<Trash2 size="1em" />}
                onClick={() => setMappings(mappings.filter((_, j) => j !== idx))}
              />
            </div>
          ))}
        </div>
        <CdsButton
          variant="link"
          size="xs"
          icon={<Plus size="1em" />}
          onClick={() => setMappings([...mappings, { path_prefix: '', service: '', deployment: '' }])}
        >
          添加自定义服务前缀映射
        </CdsButton>
      </div>
    </Form>
    </div>
  )
}

function ClientIgnore404Switch() {
  const { control } = useFormContext<SlaSettingsDraft>()
  const enabled = useWatch({ control, name: 'client4xxEnabled' })
  const { field } = useController<SlaSettingsDraft, 'client4xxIgnore404'>({ name: 'client4xxIgnore404' })
  return <Switch aria-label="忽略 404 状态码" checked={Boolean(field.value)} disabled={!enabled} onCheckedChange={field.onChange} />
}

export function SlaSettingsDrawer({ onClose, onSaved }: SlaSettingsDrawerProps) {
  const message = useMessage()
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [baseSettings, setBaseSettings] = useState<MonitorSLASettings | null>(null)
  const [draft, setDraft] = useState<SlaSettingsDraft | null>(null)

  useEffect(() => {
    getMonitorSLASettings()
      .then((data) => {
        setBaseSettings(data)
        setDraft(settingsToDraft(data))
      })
      .catch((e: Error) => message.error(e.message))
      .finally(() => setLoading(false))
  }, [message])

  const submit = async (values: SlaSettingsDraft) => {
    if (!baseSettings || saving) return
    // 表单校验（zod 里调用同一个 validateSlaDraft）已通过；这里只是取出构建好的请求体
    const res = validateAndBuildSettings(values, baseSettings)
    if (!res.settings) return
    setSaving(true)
    try {
      const saved = await updateMonitorSLASettings(res.settings)
      const feedback = slaSettingsSaveFeedback(saved)
      message[feedback.type](feedback.content)
      onSaved()
      onClose()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  const ready = Boolean(draft && baseSettings)

  return (
    <Sheet open onOpenChange={(next) => { if (!next) onClose() }}>
      <SheetContent width={700}>
        <SheetHeader
          extra={
            <div className="flex items-center gap-2">
              <CdsButton onClick={onClose}>取消</CdsButton>
              <CdsButton variant="primary" type="submit" form={FORM_ID} loading={saving} disabled={!ready}>
                保存并热生效
              </CdsButton>
            </div>
          }
        >
          <SheetTitle>SLA 告警与过滤配置（热生效）</SheetTitle>
        </SheetHeader>
        <SheetBody>
          {loading || !draft || !baseSettings ? <Loading /> : <SettingsFormBody draft={draft} baseSettings={baseSettings} onSave={submit} />}
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
