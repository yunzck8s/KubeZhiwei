import { useEffect, useId, useRef, useState } from 'react'
import { Plus, Trash2 } from 'lucide-react'
import { createSilence, previewSilence, updateSilence } from '../../api/alerts'
import { ApiError } from '../../api/client'
import type { MatchedAlertSummary, Silence } from '../../api/alerts'
import { CdsButton, ConfirmationDialog, Mono, SegmentedControl, Spinner } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { FieldError } from '../../components/ui/field'
import { Form, FormField, useZodForm } from '../../components/ui/form'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { OP_OPTIONS, extractAlertEntity, toLocalDatetimeInput } from './alertModel'
import type { MatcherOp, MatcherRow } from './alertModel'
import { ServiceSilenceFields } from './ServiceSilenceFields'
import { silenceFormSchema, toSilenceMatchers } from './silenceFormSchema'
import type { SilenceFormValues } from './silenceFormSchema'
import {
  normalizeServiceScopes,
  parseServiceMatchers,
  resolveService,
  serviceMatchers,
} from './serviceSilenceModel'
import type { ServiceSeed, ServiceTarget } from './serviceSilenceModel'

export type SilenceModalMode = 'service' | 'matcher'

export interface SilenceModalState {
  seed?: ServiceSeed
  initial: MatcherRow[]
  initialMode?: SilenceModalMode
  defaultCluster?: string
  silenceToEdit?: Silence | null
  comment?: string
  createdBy?: string
}

export interface SilenceModalProps {
  seed?: ServiceSeed
  initial: MatcherRow[]
  initialMode?: SilenceModalMode
  defaultCluster?: string
  silenceToEdit?: Silence | null
  initialComment?: string
  initialCreatedBy?: string
  onClose: () => void
  onSaved: () => void
}

const DURATION_OPTIONS = [
  { value: '30m', label: '30 分钟' },
  { value: '1h', label: '1 小时' },
  { value: '2h', label: '2 小时（推荐）' },
  { value: '6h', label: '6 小时' },
  { value: '12h', label: '12 小时' },
  { value: '24h', label: '24 小时' },
  { value: '72h', label: '72 小时（3 天）' },
]

const OP_SELECT_OPTIONS = OP_OPTIONS.map((op) => ({ value: op, label: op }))

const MONO_STYLE: React.CSSProperties = { fontFamily: 'var(--font-anthropic-mono)' }

const fieldLabelStyle: React.CSSProperties = {
  fontSize: 12,
  fontWeight: 500,
  color: 'var(--cds-text-secondary)',
  marginBottom: 6,
}

export function SilenceModal({
  initial,
  seed,
  initialMode,
  defaultCluster = '',
  silenceToEdit,
  initialComment = '',
  initialCreatedBy = '',
  onClose,
  onSaved,
}: SilenceModalProps) {
  const rowsLabelId = useId()
  const rowsErrorId = useId()
  const bodyRef = useRef<HTMLDivElement>(null)
  // 编辑和重开使用已保存的关联，避免部署变动后静默范围漂移。
  const [parsedInitial] = useState(() => seed ?? parseServiceMatchers(initial))
  const [silenceMode, setSilenceMode] = useState<SilenceModalMode>(() =>
    parsedInitial ? 'service' : (initialMode ?? 'matcher'),
  )
  const silenceModeRef = useRef<SilenceModalMode>(silenceMode)
  const [serviceCluster, setServiceCluster] = useState(() => parsedInitial?.cluster ?? defaultCluster)
  const [target, setTarget] = useState<ServiceTarget>(() =>
    parsedInitial
      ? {
          application: parsedInitial.application,
          namespace: parsedInitial.namespace,
          deployment: parsedInitial.deployment,
          scopes: parsedInitial.scopes,
        }
      : { application: '', namespace: '', deployment: '' },
  )
  const [scopeIntent, setScopeIntent] = useState(() => parsedInitial?.scopes)
  const [candidates, setCandidates] = useState<ServiceTarget[]>([])
  const [resolving, setResolving] = useState(Boolean(seed))
  const [lookupFailed, setLookupFailed] = useState(false)
  const [matcherRowsBackup, setMatcherRowsBackup] = useState<MatcherRow[]>(() =>
    // 从告警组发起时 initial 是该组的标签条件，切到高级模式后沿用。
    initial.length && !parseServiceMatchers(initial) ? initial : [{ name: '', op: '=', value: '' }],
  )

  const isServiceMode = silenceMode === 'service'
  const isEdit = Boolean(silenceToEdit)

  // 默认值只在挂载时算一次（含「现在」与「现在 + 2 小时」），用惰性初始化避免每次渲染重算
  const [defaultValues] = useState<SilenceFormValues>(() => ({
    rows: seed
      ? []
      : parsedInitial
        ? initial
        : initialMode === 'service'
          ? []
          : initial.length
            ? initial
            : [{ name: '', op: '=', value: '' }],
    mode: silenceToEdit?.status === 'pending' ? 'custom' : 'duration',
    duration: '2h',
    startsAt: silenceToEdit?.starts_at
      ? toLocalDatetimeInput(silenceToEdit.starts_at)
      : toLocalDatetimeInput(new Date().toISOString()),
    endsAt: silenceToEdit?.ends_at
      ? toLocalDatetimeInput(silenceToEdit.ends_at)
      : toLocalDatetimeInput(new Date(Date.now() + 2 * 3600 * 1000).toISOString()),
    createdBy: silenceToEdit?.created_by ?? initialCreatedBy,
    comment: silenceToEdit?.comment ?? initialComment,
  }))
  const form = useZodForm(silenceFormSchema, {
    // 与迁移前一致：只在点「创建 / 保存」时校验；提交后由 reValidateMode: 'onChange' 随输入重校验
    mode: 'onSubmit',
    defaultValues,
    // 首个错误字段的聚焦由下方 effect 统一处理（Select 没有 ref 出口，RHF 的默认聚焦会跳过它）
    shouldFocusError: false,
  })
  const { rows, mode, duration } = form.watch()
  const { isSubmitted, submitCount, errors } = form.formState
  const rowsError = errors.rows?.root?.message ?? errors.rows?.message
  const { setValue } = form
  useEffect(() => {
    if (!seed) return
    let alive = true
    resolveService(seed)
      .then((options) => {
        if (!alive) return
        setCandidates(options)
        if (options.length === 1) setTarget(options[0])
        if (options.length <= 1 && silenceModeRef.current === 'service') {
          setValue('rows', serviceMatchers(seed, options[0] ?? seed))
        }
      })
      .catch(() => {
        if (!alive) return
        setLookupFailed(true)
        if (silenceModeRef.current === 'service') {
          setValue('rows', serviceMatchers(seed, seed))
        }
      })
      .finally(() => { if (alive) setResolving(false) })
    return () => { alive = false }
  }, [seed, setValue])

  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const [previewError, setPreviewError] = useState<Error | null>(null)
  const [retry, setRetry] = useState(0)
  const [previewData, setPreviewData] = useState<{
    key: string
    matched_count: number
    items: MatchedAlertSummary[]
  } | null>(null)
  const previewKey = JSON.stringify(toSilenceMatchers(rows))
  const preview = previewData?.key === previewKey ? previewData : null

  useEffect(() => {
    if (previewKey === '[]') return
    let alive = true
    const timer = setTimeout(() => {
      setPreviewError(null)
      previewSilence(JSON.parse(previewKey))
        .then((res) => { if (alive) setPreviewData({ ...res, key: previewKey }) })
        .catch((e: unknown) => { if (alive) setPreviewError(e instanceof Error ? e : new Error('预览失败')) })
    }, 250)

    return () => {
      alive = false
      clearTimeout(timer)
    }
  }, [previewKey, retry])

  // 提交校验失败：聚焦第一个出错的控件（aria-invalid）
  useEffect(() => {
    if (submitCount > 0) bodyRef.current?.querySelector<HTMLElement>(':is(input, button, textarea)[aria-invalid="true"]')?.focus()
  }, [submitCount])

  // 提交过一次后，改动行要重新校验整体（单行 setValue 只会刷新该行自己的错误）
  const setRows = (next: MatcherRow[]) => form.setValue('rows', next, { shouldDirty: true, shouldValidate: isSubmitted })
  const setRow = (i: number, patch: Partial<MatcherRow>) => setRows(rows.map((x, j) => (j === i ? { ...x, ...patch } : x)))

  const applyServiceTarget = (nextCluster: string, nextTarget: ServiceTarget) => {
    const nextRows = serviceMatchers({ ...nextTarget, cluster: nextCluster }, nextTarget)
    if (JSON.stringify(toSilenceMatchers(nextRows)) !== previewKey) {
      setPreviewData(null)
      setPreviewError(null)
    }
    setServiceCluster(nextCluster)
    setTarget(nextTarget)
    setRows(nextRows)
  }

  const handleModeSwitch = (nextMode: SilenceModalMode) => {
    if (nextMode === silenceMode) return
    setPreviewData(null)
    setPreviewError(null)
    setError(null)
    if (silenceMode === 'matcher') {
      setMatcherRowsBackup(rows.length ? rows : [{ name: '', op: '=', value: '' }])
    }
    silenceModeRef.current = nextMode
    setSilenceMode(nextMode)
    if (nextMode === 'service') {
      const nextRows = serviceMatchers({ ...target, cluster: serviceCluster }, target)
      setValue('rows', nextRows, { shouldDirty: true, shouldValidate: false })
    } else {
      setValue('rows', matcherRowsBackup.length ? matcherRowsBackup : [{ name: '', op: '=', value: '' }], {
        shouldDirty: true,
        shouldValidate: false,
      })
    }
    if (isSubmitted) form.clearErrors('rows')
  }

  const submit = async (v: SilenceFormValues) => {
    if (isServiceMode && (!preview || previewKey === '[]' || submitting)) return
    const matchers = toSilenceMatchers(v.rows)

    setSubmitting(true)
    setError(null)
    try {
      const payload = {
        matchers,
        comment: v.comment.trim(),
        created_by: v.createdBy.trim(),
        ...(v.mode === 'duration'
          ? { duration: v.duration }
          : {
              starts_at: new Date(v.startsAt).toISOString(),
              ends_at: new Date(v.endsAt).toISOString(),
            }),
      }
      if (silenceToEdit) {
        await updateSilence(silenceToEdit.id, payload)
      } else {
        await createSilence(payload)
      }
      onSaved()
      onClose()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setSubmitting(false)
    }
  }

  const selectedScopes = normalizeServiceScopes(target.scopes)

  return (
    <ConfirmationDialog
      open
      title={isServiceMode ? (isEdit ? '编辑服务静默' : '服务静默') : isEdit ? `编辑静默规则 #${silenceToEdit?.id.slice(0, 8)}` : '新建静默规则'}
      description={isServiceMode
        ? '按应用名与工作负载选择要覆盖的告警板块。窗口内静默匹配通知，告警仍可见。'
        : '命中全部匹配条件的告警在窗口期内保持可见，但不再向企微 / 钉钉 / 飞书扇出通知。'}
      size="md"
      onClose={onClose}
      onConfirm={() => form.handleSubmit(submit)()}
      confirmLabel={isEdit ? '保存更改' : '创建静默'}
      cancelLabel="取消"
      confirmLoading={submitting}
      confirmDisabled={isServiceMode && (!preview || previewKey === '[]')}
    >
      <div ref={bodyRef}>
        <Form form={form} onSubmit={submit} className="gap-0">
          {!isEdit && (
            <div style={{ marginBottom: 14 }}>
              <SegmentedControl<SilenceModalMode>
                size="sm"
                value={silenceMode}
                onChange={handleModeSwitch}
                options={[
                  { value: 'service', label: '服务静默' },
                  { value: 'matcher', label: '标签匹配（高级）' },
                ]}
              />
            </div>
          )}

          {isServiceMode ? (
            <ServiceSilenceFields
              cluster={serviceCluster}
              exactCluster={rows.some((r) => r.name === '@service')}
              onClusterChange={(nextCluster) =>
                applyServiceTarget(nextCluster, {
                  application: '',
                  namespace: '',
                  deployment: '',
                  scopes: scopeIntent,
                })
              }
              target={target}
              onTargetChange={(nextTarget) => applyServiceTarget(serviceCluster, nextTarget)}
              scopeIntent={scopeIntent}
              onScopeIntentChange={setScopeIntent}
              seed={seed}
              isEdit={isEdit}
              defaultShowDetails={Boolean(parsedInitial)}
              candidates={candidates}
              resolving={resolving}
              lookupFailed={lookupFailed}
            />
          ) : (
          <>
          <div id={rowsLabelId} style={{ ...fieldLabelStyle, marginBottom: 8 }}>
            标签匹配条件（支持精确 =、!= 与正则 =~、!~）
          </div>
          <div
            role="group"
            aria-labelledby={rowsLabelId}
            style={{ display: 'flex', flexDirection: 'column', gap: 8, marginBottom: rowsError ? 4 : 8 }}
          >
            {rows.map((r, i) => {
              const nameInvalid = Boolean(rowsError) && r.name.trim() === ''
              const valueInvalid = Boolean(rowsError) && r.value === ''
              return (
                <div key={i} style={{ display: 'flex', alignItems: 'flex-start', gap: 8 }}>
                  <Input
                    className="flex-1" style={MONO_STYLE}
                    placeholder="标签名，如 alertname"
                    aria-label={`标签名 ${i + 1}`}
                    status={nameInvalid ? 'error' : undefined}
                    aria-invalid={nameInvalid || undefined}
                    aria-describedby={nameInvalid ? rowsErrorId : undefined}
                    value={r.name}
                    onValueChange={(v) => setRow(i, { name: v })}
                  />
                  {/* Select 的根节点是 w-full，宽度要由外层限定（className 只落在触发钮上） */}
                  <div className="w-20 shrink-0">
                    <Select<MatcherOp>
                      aria-label={`匹配方式 ${i + 1}`}
                      value={r.op}
                      options={OP_SELECT_OPTIONS}
                      onValueChange={(op) => op && setRow(i, { op })}
                    />
                  </div>
                  <Input
                    className="flex-[1.35]" style={MONO_STYLE}
                    placeholder="匹配值"
                    aria-label={`匹配值 ${i + 1}`}
                    status={valueInvalid ? 'error' : undefined}
                    aria-invalid={valueInvalid || undefined}
                    aria-describedby={valueInvalid ? rowsErrorId : undefined}
                    value={r.value}
                    onValueChange={(v) => setRow(i, { value: v })}
                  />
                  <CdsButton
                    size="icon"
                    variant="ghost"
                    aria-label={`删除第 ${i + 1} 个匹配条件`}
                    icon={<Trash2 size={14} aria-hidden="true" />}
                    disabled={rows.length <= 1}
                    onClick={() => setRows(rows.filter((_, j) => j !== i))}
                  />
                </div>
              )
            })}
          </div>
          {rowsError && (
            <FieldError id={rowsErrorId} className="mb-2">
              {rowsError}
            </FieldError>
          )}

          <div style={{ marginBottom: 14 }}>
            <CdsButton
              size="xs"
              variant="ghost"
              icon={<Plus size={14} aria-hidden="true" />}
              onClick={() => setRows([...rows, { name: '', op: '=', value: '' }])}
            >
              添加匹配条件
            </CdsButton>
          </div>
          </>
          )}

          {/* 实时命中防呆预览 */}
          <div
            style={{
              background: 'var(--cds-surface-3)',
              borderRadius: 8,
              padding: '10px 12px',
              marginBottom: 16,
              fontSize: 12,
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
              <span style={{ fontWeight: 600, color: 'var(--cds-text-secondary)' }}>实时命中活动告警预览</span>
              {previewKey === '[]' ? (
                <span>
                  {isServiceMode
                    ? selectedScopes.length === 0
                      ? '请至少选择一个静默板块'
                      : '请选择服务或补全必填关联字段'
                    : '输入标签名与匹配值后自动测算'}
                </span>
              ) : previewError instanceof ApiError && previewError.status === 400 ? (
                <span role="alert">{previewError.message}</span>
              ) : previewError ? (
                <CdsButton size="xs" variant="secondary" type="button" onClick={() => setRetry(retry + 1)}>
                  预览失败，重试
                </CdsButton>
              ) : !preview ? (
                <span style={{ color: 'var(--cds-text-tertiary)', display: 'inline-flex', alignItems: 'center', gap: 5 }}>
                  <Spinner size={11} /> 正在匹配…
                </span>
              ) : (
                <Tag tone={preview.matched_count > 0 ? 'warning' : 'neutral'}>
                  {preview.matched_count > 0
                    ? `当前命中 ${preview.matched_count} 条活动告警`
                    : '当前无活动告警命中'}
                </Tag>
              )}
            </div>
            {preview && preview.matched_count > 0 && (
              <div style={{ marginTop: 8, display: 'flex', flexDirection: 'column', gap: 4 }}>
                {preview.items.slice(0, 3).map((m) => {
                  const ent = extractAlertEntity(m.labels, m.annotations)
                  return (
                    <div key={m.fingerprint} style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
                      · {ent.scope ? `${ent.scope}/` : ''}
                      {ent.service} · <Mono style={{ fontSize: 12 }}>{m.alertname}</Mono>
                    </div>
                  )
                })}
                {preview.matched_count > 3 && (
                  <div className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                    其余 {preview.matched_count - 3} 条活动告警也将一并拦截
                  </div>
                )}
              </div>
            )}
          </div>

          {/* 生效窗口 */}
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 8,
              flexWrap: 'wrap',
              marginBottom: 10,
            }}
          >
            <div style={{ ...fieldLabelStyle, marginBottom: 0 }}>生效时间窗口</div>
            <SegmentedControl<'duration' | 'custom'>
              size="sm"
              value={mode}
              onChange={(m) => form.setValue('mode', m, { shouldDirty: true })}
              options={[
                { value: 'duration', label: '立即生效（持续时长）' },
                { value: 'custom', label: '预约起止时间' },
              ]}
            />
          </div>

          {mode === 'duration' ? (
            <div style={{ marginBottom: 16 }}>
              <Select
                className="w-full"
                aria-label="持续时长"
                value={duration}
                options={DURATION_OPTIONS}
                onValueChange={(d) => d && form.setValue('duration', d, { shouldDirty: true })}
              />
            </div>
          ) : (
            <div
              style={{
                display: 'grid',
                gridTemplateColumns: 'repeat(auto-fit, minmax(200px, 1fr))',
                gap: 10,
                marginBottom: 16,
                alignItems: 'start',
              }}
            >
              <FormField<SilenceFormValues, 'startsAt'>
                name="startsAt"
                label="开始时间"
                render={({ field, controlProps }) => (
                  <Input
                    {...controlProps}
                    type="datetime-local"
                    value={field.value}
                    onValueChange={(v) => {
                      field.onChange(v)
                      // 结束时间的错误依赖开始时间：提交过一次后一起重新校验
                      if (isSubmitted) void form.trigger('endsAt')
                    }}
                  />
                )}
              />
              <FormField<SilenceFormValues, 'endsAt'>
                name="endsAt"
                label="结束时间"
                render={({ field, controlProps }) => (
                  <Input {...controlProps} type="datetime-local" value={field.value} onValueChange={field.onChange} />
                )}
              />
            </div>
          )}

          <div
            style={{
              display: 'grid',
              gridTemplateColumns: '140px minmax(0, 1fr)',
              gap: 10,
              alignItems: 'start',
            }}
          >
            <FormField<SilenceFormValues, 'createdBy'>
              name="createdBy"
              label="创建人"
              render={({ field, controlProps }) => (
                <Input {...controlProps} placeholder="如 oncall-sre" value={field.value} onValueChange={field.onChange} />
              )}
            />
            <FormField<SilenceFormValues, 'comment'>
              name="comment"
              label="静默原因说明"
              render={({ field, controlProps }) => (
                <Input
                  {...controlProps}
                  placeholder="如：发布变更窗口，预期滚动重启"
                  value={field.value}
                  onValueChange={field.onChange}
                />
              )}
            />
          </div>

          {error && <Alert tone="error" showIcon style={{ marginTop: 14 }} title={error} />}
        </Form>
      </div>
    </ConfirmationDialog>
  )
}
