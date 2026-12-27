import { useId, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { ChevronLeft, ChevronRight, Rocket } from 'lucide-react'
import { getMarketClusterEnvHints } from '../../api/market'
import type { MarketAppDetailResp, MarketChartVersion } from '../../api/market'
import {
  cleanupMarketStackConflicts,
  installMarketStack,
  previewMarketStack,
  upgradeMarketStack,
} from '../../api/marketStack'
import type {
  MarketStackConflictMatch,
  MarketStackInstanceView,
  MarketStackParamSpec,
  MarketStackPreviewResp,
  MarketStackSpec,
} from '../../api/marketStack'
import { useApp } from '../../context/AppContext'
import { useAuth } from '../../context/AuthContext'
import { useApi } from '../../hooks/useApi'
import {
  CdsButton,
  CdsMetaGrid,
  ConfirmationDialog,
  ErrorState,
  Mono,
  SkeletonBlock,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { FieldError } from '../../components/ui/field'
import { Input, PasswordInput } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Select } from '../../components/ui/select'
import { WizardExpandable } from '../../components/motion/WizardExpandable'
import { Switch } from '../../components/ui/switch'
import { useMessage } from '../../components/ui/use-message'
import {
  buildInitialStackParams,
  evalStackConditionExpr,
  getConditionalValuesNotes,
  isParamVisible,
  resolveStackDefaultValue,
} from '../../lib/marketModel'
import { MarketStackPreviewPanel } from './MarketStackPreviewPanel'
import { MarketStackProgress } from './MarketStackProgress'
import { useStepRefocus } from './useStepRefocus'

const TARGET_REQUIRED = '请完善目标集群、命名空间与实例名称'
const labelCls = 'mb-1 block text-footnote text-[var(--cds-text-secondary)]'
const panelCls = 'rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)]'

export interface MarketStackWizardProps {
  open: boolean
  mode: 'install' | 'upgrade' | 'inspect'
  detail: MarketAppDetailResp | null
  detailLoading?: boolean
  detailError?: string | null
  onRetryDetail?: () => void
  initialCluster?: string
  initialChartVersion?: string
  initialInstance?: MarketStackInstanceView | null
  onClose: () => void
  onFinished?: () => void
  onOpenUpload?: (presetAppId?: string) => void
}

export function MarketStackWizard({
  open,
  mode,
  detail,
  detailLoading = false,
  detailError = null,
  onRetryDetail,
  initialCluster,
  initialChartVersion,
  initialInstance = null,
  onClose,
  onFinished,
  onOpenUpload,
}: MarketStackWizardProps) {
  const navigate = useNavigate()
  const { clusters, cluster, namespace: globalNs, namespaceOptions } = useApp()
  const auth = useAuth()
  const message = useMessage()
  const uid = useId()

  const stackCharts = useMemo(() => {
    const all = detail?.charts ?? []
    const onlyStacks = all.filter((c) => c.package_kind === 'stack' || Boolean(c.stack_spec))
    return onlyStacks.length > 0 ? onlyStacks : all
  }, [detail?.charts])

  const defaultChartVer =
    initialChartVersion || initialInstance?.chart_version || stackCharts[0]?.version || ''

  const syncKey = `${open ? '1' : '0'}:${mode}:${detail?.app.id ?? ''}:${initialCluster ?? ''}:${initialChartVersion ?? ''}:${initialInstance?.id ?? ''}`
  const [prevSyncKey, setPrevSyncKey] = useState(syncKey)

  const [step, setStep] = useState(mode === 'inspect' && initialInstance ? 2 : 0)
  const stepRef = useStepRefocus(step, open)
  const [targetCluster, setTargetCluster] = useState(
    initialInstance?.cluster || initialCluster || cluster || clusters[0] || '',
  )
  const [chartVersion, setChartVersion] = useState(defaultChartVer)
  const [targetNs, setTargetNs] = useState(
    initialInstance?.namespace || globalNs || 'vmks',
  )
  const [instanceName, setInstanceName] = useState(
    initialInstance?.instance_name || detail?.app.slug || detail?.app.id || '',
  )
  const [params, setParams] = useState<Record<string, unknown>>({})
  const [touchedParams, setTouchedParams] = useState<Record<string, boolean>>({})
  const [prevInitParamsKey, setPrevInitParamsKey] = useState('')

  const [previewLoading, setPreviewLoading] = useState(false)
  const [previewData, setPreviewData] = useState<MarketStackPreviewResp | null>(null)
  const [selectedPreviewStepId, setSelectedPreviewStepId] = useState('')
  const [previewViewKind, setPreviewViewKind] = useState<'diff' | 'manifest' | 'values'>('diff')
  const [ignoreWarnings, setIgnoreWarnings] = useState(false)

  const [submitting, setSubmitting] = useState(false)
  const [activeInstance, setActiveInstance] = useState<MarketStackInstanceView | null>(initialInstance)
  const [cleanupConflict, setCleanupConflict] = useState<MarketStackConflictMatch | null>(null)
  const [cleaningConflict, setCleaningConflict] = useState(false)
  // 校验时机与迁移前一致：只在点「下一步：预检与 Diff 预览」时校验（原来是 message.warning），之后随输入重验，错误落在字段下面
  const [validated, setValidated] = useState(false)
  const [metaError, setMetaError] = useState('')
  const clusterError = validated && !targetCluster ? TARGET_REQUIRED : undefined
  const nsError = validated && !targetNs.trim() ? TARGET_REQUIRED : undefined
  const nameError = validated && !instanceName.trim() ? TARGET_REQUIRED : undefined

  if (prevSyncKey !== syncKey) {
    setPrevSyncKey(syncKey)
    if (open) {
      const firstSpec = stackCharts[0]?.stack_spec
      setStep(mode === 'inspect' && initialInstance ? 2 : 0)
      setTargetCluster(initialInstance?.cluster || initialCluster || cluster || clusters[0] || '')
      setChartVersion(defaultChartVer)
      setTargetNs(
        initialInstance?.namespace || firstSpec?.metadata?.default_namespace || globalNs || 'default',
      )
      setInstanceName(
        initialInstance?.instance_name || firstSpec?.metadata?.app_slug || detail?.app.slug || detail?.app.id || '',
      )
      setParams({})
      setTouchedParams({})
      setPrevInitParamsKey('')
      setPreviewData(null)
      setSelectedPreviewStepId('')
      setPreviewViewKind('diff')
      setIgnoreWarnings(false)
      setActiveInstance(initialInstance ?? null)
      setCleanupConflict(null)
      setValidated(false)
      setMetaError('')
    }
  }

  const selectedChart: MarketChartVersion | undefined = useMemo(
    () => stackCharts.find((c) => c.version === chartVersion) ?? stackCharts[0],
    [stackCharts, chartVersion],
  )
  const stackSpec: MarketStackSpec | null = selectedChart?.stack_spec ?? null

  const canMarketRead = auth.me ? auth.canAccess('market.read', { scopeLevel: 'platform' }) : false
  const canHelmWriteTarget = auth.me
    ? auth.canAccess('helm.write', {
        cluster: targetCluster,
        namespace: targetNs.trim(),
        scopeLevel: 'namespace',
      })
    : false

  const envHintsApi = useApi(
    () => getMarketClusterEnvHints(targetCluster || undefined),
    [targetCluster],
    {
      enabled: open && canMarketRead && Boolean(targetCluster),
      resetKey: targetCluster || 'default',
    },
  )
  const envHints = envHintsApi.data

  const initParamsKey = stackSpec
    ? `${targetCluster}:${selectedChart?.id ?? selectedChart?.version ?? ''}:${envHints ? 'hints' : 'nohints'}:${initialInstance?.id ?? ''}`
    : ''
  if (initParamsKey && prevInitParamsKey !== initParamsKey && stackSpec) {
    setPrevInitParamsKey(initParamsKey)
    const computed = buildInitialStackParams(stackSpec, envHints, initialInstance?.params)
    setParams((prev) => {
      const next = { ...computed }
      for (const [k, v] of Object.entries(prev)) {
        if (touchedParams[k]) next[k] = v
      }
      return next
    })
    if (!initialInstance && stackSpec.metadata?.default_namespace && !globalNs) {
      setTargetNs(stackSpec.metadata.default_namespace)
    }
    if (!initialInstance && !instanceName && stackSpec.metadata?.app_slug) {
      setInstanceName(stackSpec.metadata.app_slug)
    }
  }

  const visibleParams = useMemo(
    () => (stackSpec?.parameters ?? []).filter((p) => isParamVisible(p, params, envHints)),
    [stackSpec?.parameters, params, envHints],
  )

  const stepSummary = useMemo(() => {
    const all = stackSpec?.steps ?? []
    const enabled = all.filter((s) => !s.enabled_when || evalStackConditionExpr(s.enabled_when, params, envHints))
    return { total: all.length, enabled: enabled.length, enabledIds: enabled.map((s) => s.id) }
  }, [stackSpec?.steps, params, envHints])

  const nsSelectOptions = useMemo(() => {
    const base = namespaceOptions.filter((n) => n.v).map((n) => ({ value: n.v, label: n.label }))
    const cur = targetNs.trim()
    if (cur && !base.some((o) => o.value === cur)) {
      return [{ value: cur, label: cur }, ...base]
    }
    return base
  }, [namespaceOptions, targetNs])

  const clusterSelectOptions = useMemo(() => {
    const set = new Set<string>(clusters)
    if (targetCluster) set.add(targetCluster)
    return Array.from(set).map((c) => ({ value: c, label: c }))
  }, [clusters, targetCluster])

  const missingRequiredParams = useMemo(() => {
    return visibleParams.filter((p) => {
      if (!p.required) return false
      if (mode === 'upgrade' && p.type === 'secret' && initialInstance?.params?.[p.name]) return false
      const val = params[p.name]
      return val === undefined || val === null || String(val).trim() === ''
    })
  }, [visibleParams, params, mode, initialInstance?.params])

  const paramError = (p: MarketStackParamSpec) => validated && missingRequiredParams.some((m) => m.name === p.name)

  function updateParam(name: string, val: unknown) {
    setTouchedParams((prev) => ({ ...prev, [name]: true }))
    setParams((prev) => ({ ...prev, [name]: val }))
  }

  async function handleRunPreview() {
    if (!detail || !selectedChart?.id) {
      setMetaError('缺少 Stack Chart 版本元数据，无法预览')
      return
    }
    setMetaError('')
    setValidated(true)
    const firstInvalidId = !targetCluster
      ? `${uid}-cluster`
      : !targetNs.trim()
        ? `${uid}-ns`
        : !instanceName.trim()
          ? `${uid}-name`
          : missingRequiredParams.length > 0
            ? `${uid}-p-${missingRequiredParams[0].name}`
            : ''
    if (firstInvalidId) {
      requestAnimationFrame(() => document.getElementById(firstInvalidId)?.focus())
      return
    }
    setPreviewLoading(true)
    setPreviewData(null)
    setIgnoreWarnings(false)
    try {
      const res = await previewMarketStack({
        cluster: targetCluster,
        namespace: targetNs.trim(),
        instance_name: instanceName.trim(),
        app_id: detail.app.id,
        chart_version_id: selectedChart.id,
        params,
      })
      setPreviewData(res)
      const firstEnabled = res.steps.find((s) => s.enabled) ?? res.steps[0]
      setSelectedPreviewStepId(firstEnabled?.step_id ?? '')
      setStep(1)
    } catch (e) {
      message.error((e as Error).message || 'Stack Dry-Run 预检失败')
    } finally {
      setPreviewLoading(false)
    }
  }

  async function handleStartDeploy() {
    if (!detail || !selectedChart?.id || submitting) return
    setSubmitting(true)
    try {
      const payload = {
        cluster: targetCluster,
        namespace: targetNs.trim(),
        instance_name: instanceName.trim(),
        app_id: detail.app.id,
        chart_version_id: selectedChart.id,
        params,
        ignore_warnings: ignoreWarnings,
      }
      const inst =
        mode === 'upgrade' && initialInstance?.id
          ? await upgradeMarketStack(initialInstance.id, payload)
          : await installMarketStack(payload)
      setActiveInstance(inst)
      setStep(2)
    } catch (e) {
      message.error((e as Error).message || '提交 Stack 编排任务失败')
    } finally {
      setSubmitting(false)
    }
  }

  const conditionalNotes = useMemo(() => {
    const backendNotes = previewData?.resolved_values_notes ?? []
    if (backendNotes.length > 0) return backendNotes
    return getConditionalValuesNotes(stackSpec, previewData?.env_hints ?? envHints, params)
  }, [previewData?.resolved_values_notes, previewData?.env_hints, stackSpec, envHints, params])

  const hasWarnings = Boolean(
    previewData &&
      (previewData.warnings.length > 0 ||
        previewData.preflight_checks.some((c) => c.status === 'warn')),
  )

  async function handleCleanupConflict() {
    if (!cleanupConflict || !detail?.app.id) return
    const releaseNames = cleanupConflict.existing_releases?.length
      ? cleanupConflict.existing_releases
      : cleanupConflict.release_names ?? []
    setCleaningConflict(true)
    try {
      const res = await cleanupMarketStackConflicts({
        app_id: detail.app.id,
        chart_version_id: selectedChart?.id,
        cluster: targetCluster,
        namespace: cleanupConflict.namespace,
        release_names: releaseNames,
        confirm: true,
      })
      const cleanedCount = res.cleaned?.length ?? res.deleted?.length ?? releaseNames.length
      message.success(res.message || `已清理 ${cleanedCount} 个冲突 Release，正在重新执行预检…`)
      setCleanupConflict(null)
      await handleRunPreview()
    } catch (e) {
      message.error((e as Error).message || '清理冲突旧栈失败')
    } finally {
      setCleaningConflict(false)
    }
  }

  function handleTriggerRehydrateUpload() {
    const appId = detail?.app.id
    if (onOpenUpload) {
      onOpenUpload(appId)
      return
    }
    onClose()
    if (appId) navigate(`/market/${encodeURIComponent(appId)}`)
    message.info('请上传原离线包以补传恢复已淘汰镜像的 S3 归档')
  }

  const evictedImages = useMemo(
    () => (previewData?.resolved_images ?? []).filter((img) => img.sync_source === 'evicted_unavailable'),
    [previewData?.resolved_images],
  )

  const detailPending = detailLoading && !detail
  const targetLocked = mode !== 'install'
  const blockDeploy = Boolean(
    !previewData ||
      previewData.blocked ||
      evictedImages.length > 0 ||
      !canHelmWriteTarget ||
      (hasWarnings && !ignoreWarnings),
  )

  function renderParamInput(p: MarketStackParamSpec, ids: { id: string; labelId: string; errId: string }, invalid: boolean) {
    const val = params[p.name]
    const scList = envHints?.storage_classes ?? []
    const resolvedPlaceholder = p.default !== undefined ? String(resolveStackDefaultValue(p.default, envHints) ?? '') : ''
    const aria = { 'aria-invalid': invalid ? (true as const) : undefined, 'aria-describedby': invalid ? ids.errId : undefined }
    const status = invalid ? ('error' as const) : undefined

    if (p.type === 'boolean') {
      return <Switch size="sm" aria-labelledby={ids.labelId} checked={Boolean(val)} onCheckedChange={(checked) => updateParam(p.name, checked)} />
    }
    if (p.type === 'number') {
      return (
        <NumberInput
          id={ids.id}
          {...aria}
          status={status}
          value={typeof val === 'number' ? val : undefined}
          onChange={(next) => updateParam(p.name, next)}
          placeholder={resolvedPlaceholder || '请输入数值'}
        />
      )
    }
    if (p.type === 'storage_class') {
      const opts = scList.map((sc) => ({ value: sc, label: sc === envHints?.default_storage_class ? `${sc} (集群默认)` : sc }))
      if (typeof val === 'string' && val && !scList.includes(val)) opts.unshift({ value: val, label: val })
      return (
        <Combobox
          id={ids.id}
          {...aria}
          status={status}
          allowClear
          value={typeof val === 'string' && val ? val : null}
          onValueChange={(next) => updateParam(p.name, next ?? '')}
          placeholder={envHints?.default_storage_class || '选择或留空使用默认 StorageClass'}
          options={opts}
        />
      )
    }
    if (p.type === 'secret') {
      return (
        <PasswordInput
          id={ids.id}
          {...aria}
          status={status}
          value={typeof val === 'string' ? val : ''}
          onChange={(e) => updateParam(p.name, e.target.value)}
          placeholder={mode === 'upgrade' ? '留空则沿用已保存密文' : '请输入敏感凭据'}
          autoComplete="new-password"
          spellCheck={false}
        />
      )
    }
    return (
      <Input
        id={ids.id}
        {...aria}
        status={status}
        value={val === undefined || val === null ? '' : String(val)}
        onChange={(e) => updateParam(p.name, e.target.value)}
        placeholder={resolvedPlaceholder || `请输入 ${p.label || p.name}`}
      />
    )
  }

  return (
    <ConfirmationDialog
      open={open}
      onClose={() => { if (!submitting) onClose() }}
      size="2xl"
      icon={<Rocket size={16} aria-hidden="true" />}
      title={`Stack 多组件套装向导 · ${detail?.app.display_name || detail?.app.id || initialInstance?.instance_name || ''}`}
      footer={
        <div className="flex w-full items-center justify-between">
          <div>
            {step === 1 && (
              <CdsButton variant="secondary" size="md" icon={<ChevronLeft size={14} aria-hidden="true" />} onClick={() => setStep(0)}>
                上一步
              </CdsButton>
            )}
          </div>
          <div className="flex gap-2">
            <CdsButton variant="secondary" size="md" onClick={onClose} disabled={submitting}>
              {step === 2 ? '关闭' : '取消'}
            </CdsButton>
            {step === 0 && (
              <CdsButton variant="primary" size="md" loading={previewLoading} disabled={detailPending || !stackSpec || !canHelmWriteTarget} icon={<ChevronRight size={14} aria-hidden="true" />} onClick={() => void handleRunPreview()}>
                下一步：预检与 Diff 预览
              </CdsButton>
            )}
            {step === 1 && (
              <CdsButton variant="primary" size="md" loading={submitting} disabled={blockDeploy} icon={<Rocket size={14} aria-hidden="true" />} onClick={() => void handleStartDeploy()}>
                {mode === 'upgrade' ? '确认升级 Stack' : '确认部署 Stack'}
              </CdsButton>
            )}
          </div>
        </div>
      }
    >
      <div ref={stepRef} tabIndex={-1} data-cds-popup="" role="group" aria-label={`第 ${step + 1} 步`} className="flex flex-col gap-4 outline-none">
        <WizardExpandable
          compact
          activeStep={step}
          allowJumpBack={step < 2}
          onStepChange={(idx) => {
            if (idx < step && step < 2) setStep(idx)
          }}
          steps={[
            { id: 'params', title: '参数配置' },
            { id: 'preview', title: '预检与 Diff 预览' },
            { id: 'deploy', title: '部署与监控' },
          ]}
        />

        {step < 2 && detailPending ? (
          <SkeletonBlock rows={5} label="正在加载 Stack 编排规格…" />
        ) : step < 2 && detailError && !detail ? (
          <ErrorState message={detailError} retry={onRetryDetail} />
        ) : step < 2 && !stackSpec ? (
          <Alert tone="warning" showIcon title="当前版本未包含 stack_spec 编排声明，请确认离线包格式" />
        ) : null}

        {step === 0 && stackSpec && (
          <div className="flex flex-col gap-3.5">
            {!canHelmWriteTarget && (
              <Alert tone="error" showIcon title={`当前账号缺少集群 ${targetCluster || '默认'} / 命名空间 ${targetNs || '未指定'} 的 helm.write 权限`} />
            )}
            {metaError && <Alert tone="warning" showIcon title={metaError} />}

            <div className="flex flex-wrap items-start gap-3">
              <div className="min-w-0 flex-[1_1_180px]">
                <label htmlFor={`${uid}-cluster`} className={labelCls}>目标集群</label>
                <Select
                  id={`${uid}-cluster`}
                  disabled={targetLocked}
                  value={targetCluster || null}
                  onValueChange={(v) => setTargetCluster(v ?? '')}
                  options={clusterSelectOptions}
                  placeholder="选择目标集群"
                  status={clusterError ? 'error' : undefined}
                  aria-describedby={clusterError ? `${uid}-cluster-error` : undefined}
                />
                <FieldError id={`${uid}-cluster-error`} className="mt-1">{clusterError}</FieldError>
              </div>
              <div className="min-w-0 flex-[1_1_180px]">
                <label htmlFor={`${uid}-ns`} className={labelCls}>命名空间 (Namespace)</label>
                <Combobox
                  id={`${uid}-ns`}
                  disabled={targetLocked}
                  value={targetNs}
                  // 删空输入框文字时 Base UI 回传 null；旧版 Select showSearch 没有 allowClear，删空搜索文字不改已选值，这里同样忽略
                  onValueChange={(v) => {
                    if (v != null) setTargetNs(String(v))
                  }}
                  options={nsSelectOptions}
                  status={nsError ? 'error' : undefined}
                  aria-describedby={nsError ? `${uid}-ns-error` : undefined}
                />
                <FieldError id={`${uid}-ns-error`} className="mt-1">{nsError}</FieldError>
              </div>
              <div className="min-w-0 flex-[1_1_180px]">
                <label htmlFor={`${uid}-name`} className={labelCls}>Stack 实例名称</label>
                <Input
                  id={`${uid}-name`}
                  disabled={targetLocked}
                  value={instanceName}
                  onChange={(e) => setInstanceName(e.target.value)}
                  placeholder="如 vmks-stack"
                  status={nameError ? 'error' : undefined}
                  aria-describedby={nameError ? `${uid}-name-error` : undefined}
                />
                <FieldError id={`${uid}-name-error`} className="mt-1">{nameError}</FieldError>
              </div>
              <div className="min-w-0 flex-[1_1_180px]">
                <label htmlFor={`${uid}-ver`} className={labelCls}>套装版本</label>
                <Select
                  id={`${uid}-ver`}
                  value={selectedChart?.version ?? null}
                  onValueChange={(v) => setChartVersion(v ?? '')}
                  options={stackCharts.map((c) => ({ value: c.version, label: `${c.version} (App ${c.app_version || '—'})` }))}
                />
              </div>
            </div>

            {envHints && (
              <CdsMetaGrid
                size="sm"
                columns={2}
                items={[
                  { key: 'nodes', label: '集群节点数', value: String(envHints.node_count ?? '—'), mono: true },
                  { key: 'master', label: '控制面 IP', value: envHints.master_ip || '—', mono: true },
                  { key: 'sc', label: '默认 StorageClass', value: envHints.default_storage_class || '—', mono: true },
                  { key: 'steps', label: '待执行编排步骤', value: `${stepSummary.enabled}/${stepSummary.total} 步`, mono: true },
                ]}
              />
            )}

            {visibleParams.length > 0 && (
              <div className={`${panelCls} p-3`}>
                <div className="mb-2.5 text-body font-semibold text-[var(--cds-text-primary)]">
                  套装参数配置
                </div>
                <div className="flex flex-col gap-2.5">
                  {visibleParams.map((p) => {
                    const ids = { id: `${uid}-p-${p.name}`, labelId: `${uid}-p-${p.name}-label`, errId: `${uid}-p-${p.name}-error` }
                    const invalid = paramError(p)
                    return (
                      <div key={p.name} className="flex flex-wrap items-start justify-between gap-3">
                        <div className="min-w-[220px] flex-[1_1_260px]">
                          <div className="flex items-center gap-1.5">
                            <label id={ids.labelId} htmlFor={ids.id} className="text-footnote font-medium text-[var(--cds-text-primary)]">
                              {p.label || p.name}
                            </label>
                            {p.required && <Tag tone="error">必填</Tag>}
                            <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{p.name}</Mono>
                          </div>
                          {p.description && (
                            <div className="mt-0.5 text-caption text-[var(--cds-text-tertiary)]">
                              {p.description}
                            </div>
                          )}
                        </div>
                        <div className="min-w-[220px] flex-[1_1_280px]">
                          {renderParamInput(p, ids, invalid)}
                          <FieldError id={ids.errId} className="mt-1">{invalid ? `请填写必填参数：${p.label || p.name}` : undefined}</FieldError>
                        </div>
                      </div>
                    )
                  })}
                </div>
              </div>
            )}
          </div>
        )}

        {step === 1 && previewData && (
          <MarketStackPreviewPanel
            uid={uid}
            previewData={previewData}
            targetCluster={targetCluster}
            targetNs={targetNs}
            isSuperAdmin={auth.isSuperAdmin}
            evictedImages={evictedImages}
            conditionalNotes={conditionalNotes}
            hasWarnings={hasWarnings}
            ignoreWarnings={ignoreWarnings}
            onIgnoreWarningsChange={setIgnoreWarnings}
            selectedStepId={selectedPreviewStepId}
            onSelectedStepIdChange={setSelectedPreviewStepId}
            viewKind={previewViewKind}
            onViewKindChange={setPreviewViewKind}
            onCleanupConflict={setCleanupConflict}
            onRehydrate={handleTriggerRehydrateUpload}
          />
        )}

        {step === 2 && activeInstance && (
          <MarketStackProgress
            instanceId={activeInstance.id}
            initialInstance={activeInstance}
            cluster={targetCluster}
            namespace={targetNs}
            onFinished={onFinished}
            onRetried={(updated) => setActiveInstance(updated)}
          />
        )}
      </div>

      <ConfirmationDialog
        open={Boolean(cleanupConflict)}
        onClose={() => {
          if (!cleaningConflict) setCleanupConflict(null)
        }}
        onConfirm={() => void handleCleanupConflict()}
        variant="danger"
        confirmLoading={cleaningConflict}
        title="清理冲突旧栈 Release"
        confirmLabel="确认卸载并重新预检"
      >
        {cleanupConflict && (
          <div className="flex flex-col gap-2">
            <Alert
              tone="warning"
              showIcon
              title="该操作将受控卸载下方冲突 Helm Release 并等待关联 Pod 终止，清理后自动重新运行 Stack 预检。"
            />
            <CdsMetaGrid
              size="sm"
              columns={2}
              items={[
                { key: 'cluster', label: '目标集群', value: targetCluster || '默认', mono: true },
                { key: 'ns', label: '命名空间', value: cleanupConflict.namespace || targetNs, mono: true },
                {
                  key: 'rels',
                  label: '待清理 Release',
                  value:
                    (cleanupConflict.existing_releases?.length
                      ? cleanupConflict.existing_releases
                      : cleanupConflict.release_names ?? []
                    ).join(', ') || '—',
                  mono: true,
                },
              ]}
            />
          </div>
        )}
      </ConfirmationDialog>
    </ConfirmationDialog>
  )
}
