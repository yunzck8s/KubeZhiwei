import { Suspense, lazy, useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { ChevronLeft, ChevronRight, CloudUpload, Rocket } from 'lucide-react'
import { ApiError } from '../../api/client'
import {
  getMarketChartDetail,
  getMarketClusterEnvHints,
  getMarketTask,
  installMarketRelease,
  previewMarketRelease,
  upgradeMarketChart,
  upgradeMarketImage,
} from '../../api/market'
import type {
  MarketAppDetailResp,
  MarketChartVersion,
  MarketDeployHooksInput,
  MarketDeployMode,
  MarketPreviewResp,
  MarketReleaseItem,
  MarketReleaseTask,
} from '../../api/market'
import { useApp } from '../../context/AppContext'
import { useAuth } from '../../context/AuthContext'
import { useApi } from '../../hooks/useApi'
import { useVisibilityPoll } from '../../hooks/useVisibilityPoll'
import { observeOperation, startOperation } from '../../stores/localOperations'
import {
  CdsButton,
  ConfirmationDialog,
  ErrorState,
  Mono,
  SegmentedControl,
  SkeletonBlock,
  Spinner,
  WriteOnly,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { FieldError } from '../../components/ui/field'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { WizardExpandable } from '../../components/motion/WizardExpandable'
import { Switch } from '../../components/ui/switch'
import { Text } from '../../components/ui/typography'
import { useMessage } from '../../components/ui/use-message'
import {
  buildInitialHooksInput,
  detectStorageClassesInYaml,
  getVariantLabel,
  normalizeHooksPayload,
  normalizeToolImageOptions,
  parseDeployDefaultsHint,
  replaceRegistryPrefixInYaml,
  replaceStorageClassInYaml,
} from '../../lib/marketModel'
import { tagColorToTone } from './marketTagTone'
import { MarketDeployPreviewStep, MarketDeployProgressStep } from './MarketDeployResultSteps'
import { MarketClusterCompatAlert, MarketHooksForm } from './MarketHooksForm'
import { useStepRefocus } from './useStepRefocus'

const YamlEditor = lazy(() => import('../../components/YamlEditor'))

export interface MarketDeployWizardProps {
  open: boolean
  detail: MarketAppDetailResp | null
  detailLoading?: boolean
  detailError?: string | null
  onRetryDetail?: () => void
  initialMode?: 'install' | 'upgrade_image' | 'upgrade_chart'
  initialCluster?: string
  initialChartVersion?: string
  initialVariant?: string
  initialRelease?: MarketReleaseItem | null
  initialNamespace?: string
  initialReleaseName?: string
  onClose: () => void
  onFinished?: () => void
  onOpenUpload?: (presetAppId?: string) => void
}

function isTerminalTaskStatus(status?: string): boolean {
  return status === 'succeeded' || status === 'failed' || status === 'cancelled'
}

function isEvictedArchiveError(err: unknown): boolean {
  if (err instanceof ApiError && err.status === 410) return true
  const msg = err instanceof Error ? err.message : String(err ?? '')
  return /MARKET_IMAGE_TAR_EVICTED|镜像 S3 离线归档已过期清理|410\b/i.test(msg)
}

const TARGET_REQUIRED = '请填写目标命名空间与 Release 名称'
const labelCls = 'mb-1 block text-footnote text-[var(--cds-text-secondary)]'
const panelCls = 'rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)]'

export function MarketDeployWizard({
  open,
  detail,
  detailLoading = false,
  detailError = null,
  onRetryDetail,
  initialMode = 'install',
  initialCluster,
  initialChartVersion,
  initialVariant,
  initialRelease,
  initialNamespace,
  initialReleaseName,
  onClose,
  onFinished,
  onOpenUpload,
}: MarketDeployWizardProps) {
  const navigate = useNavigate()
  const { cluster, namespace: globalNs, namespaceOptions } = useApp()
  const auth = useAuth()
  const message = useMessage()
  const uid = useId()

  const charts = useMemo(() => detail?.charts ?? [], [detail])
  const images = useMemo(() => detail?.images ?? [], [detail])
  const defaultChartVer =
    initialMode === 'upgrade_image'
      ? initialRelease?.chart_version || initialChartVersion || charts[0]?.version || ''
      : initialChartVersion || charts[0]?.version || initialRelease?.chart_version || ''
  const defaultVariant = initialRelease?.variant || initialVariant || charts[0]?.variant || 'default'
  const defaultImageId = images[0]?.id ?? ''

  const syncKey = `${open ? '1' : '0'}:${detail?.app.id ?? ''}:${initialMode}:${initialCluster ?? ''}:${initialChartVersion ?? ''}:${initialVariant ?? ''}:${initialRelease?.cluster ?? ''}:${initialRelease?.namespace ?? ''}:${initialRelease?.release_name ?? ''}:${initialRelease?.revision ?? ''}:${initialReleaseName ?? ''}:${initialNamespace ?? ''}`
  const [prevSyncKey, setPrevSyncKey] = useState(syncKey)

  const [step, setStep] = useState(0)
  const stepRef = useStepRefocus(step, open)
  const [mode, setMode] = useState<'install' | 'upgrade_image' | 'upgrade_chart'>(initialMode)
  const [chartVersion, setChartVersion] = useState(defaultChartVer)
  const [variant, setVariant] = useState(defaultVariant)
  const [imageId, setImageId] = useState(defaultImageId)
  const [targetNs, setTargetNs] = useState(initialRelease?.namespace || initialNamespace || globalNs || 'default')
  const [releaseName, setReleaseName] = useState(initialRelease?.release_name || initialReleaseName || '')
  const [updateImageOnUpgrade, setUpdateImageOnUpgrade] = useState(false)
  const [upgradeCrds, setUpgradeCrds] = useState(false)
  const [atomic, setAtomic] = useState(true)
  const [rewriteValuesRegistry, setRewriteValuesRegistry] = useState(false)
  const [targetScOverride, setTargetScOverride] = useState('')
  const [hooksInput, setHooksInput] = useState<MarketDeployHooksInput>({})
  // 校验时机与迁移前一致：只在点「下一步」/「Dry-Run 预检与 Diff」时校验；之后随输入重验（原来是 message.warning，现在落到字段下面）
  const [targetTouched, setTargetTouched] = useState(false)
  const nsError = targetTouched && !targetNs.trim() ? TARGET_REQUIRED : undefined
  const nameError = targetTouched && !releaseName.trim() ? TARGET_REQUIRED : undefined

  const [baseValuesYaml, setBaseValuesYaml] = useState('')
  const [valuesYaml, setValuesYaml] = useState('')
  const [prevLoadedChartKey, setPrevLoadedChartKey] = useState('')
  const [prevEnvHintsKey, setPrevEnvHintsKey] = useState('')

  const [previewLoading, setPreviewLoading] = useState(false)
  const [previewData, setPreviewData] = useState<MarketPreviewResp | null>(null)
  const [previewTab, setPreviewTab] = useState<'values' | 'manifest'>('values')
  const [evictedError, setEvictedError] = useState<string | null>(null)

  const [submitting, setSubmitting] = useState(false)
  const [taskId, setTaskId] = useState('')
  const [taskState, setTaskState] = useState<MarketReleaseTask | null>(null)

  const onFinishedRef = useRef(onFinished)
  useEffect(() => {
    onFinishedRef.current = onFinished
  }, [onFinished])

  const completedTaskIdRef = useRef<string>('')
  const pollInFlightRef = useRef(false)
  const activeTaskKeyRef = useRef<string>('')

  if (prevSyncKey !== syncKey) {
    setPrevSyncKey(syncKey)
    if (open) {
      setStep(0)
      setMode(initialMode)
      setChartVersion(defaultChartVer)
      setVariant(defaultVariant)
      setImageId(defaultImageId)
      setTargetNs(initialRelease?.namespace || initialNamespace || globalNs || 'default')
      setReleaseName(initialRelease?.release_name || initialReleaseName || detail?.app.slug || detail?.app.id || '')
      setUpdateImageOnUpgrade(false)
      setUpgradeCrds(false)
      setAtomic(true)
      setRewriteValuesRegistry(false)
      setTargetScOverride('')
      setHooksInput({})
      setTargetTouched(false)
      setValuesYaml(initialRelease?.values_yaml || '')
      setBaseValuesYaml(initialRelease?.values_yaml || '')
      setPrevLoadedChartKey('')
      setPrevEnvHintsKey('')
      setPreviewData(null)
      setPreviewTab('values')
      setEvictedError(null)
      setTaskId('')
      setTaskState(null)
    }
  }

  const effectiveCluster =
    (mode !== 'install' ? initialRelease?.cluster : undefined) ||
    initialRelease?.cluster ||
    initialCluster ||
    cluster ||
    ''

  const uniqueVersionCharts = useMemo(() => {
    const seen = new Set<string>()
    const out: MarketChartVersion[] = []
    for (const c of charts) {
      if (!seen.has(c.version)) {
        seen.add(c.version)
        out.push(c)
      }
    }
    return out
  }, [charts])

  const versionVariants = useMemo(
    () => charts.filter((c) => c.version === chartVersion),
    [charts, chartVersion],
  )
  const effectiveVariant = useMemo(() => {
    if (versionVariants.length === 0) return variant || 'default'
    const exact = versionVariants.find((c) => (c.variant || 'default') === (variant || 'default'))
    return exact ? exact.variant || 'default' : versionVariants[0].variant || 'default'
  }, [versionVariants, variant])

  const selectedVersionChart = useMemo(
    () => versionVariants.find((c) => (c.variant || 'default') === effectiveVariant) ?? versionVariants[0],
    [versionVariants, effectiveVariant],
  )

  const chartImages = useMemo(() => {
    if (!selectedVersionChart?.id) return images
    const matched = images.filter((im) => !im.chart_version_id || im.chart_version_id === selectedVersionChart.id)
    return matched.length > 0 ? matched : images
  }, [images, selectedVersionChart])

  const canMarketRead = auth.me ? auth.canAccess('market.read', { scopeLevel: 'platform' }) : false
  const canHelmWriteTarget = auth.me
    ? auth.canAccess('helm.write', {
        cluster: effectiveCluster,
        namespace: targetNs.trim(),
        scopeLevel: 'namespace',
      })
    : false
  const canHelmReadTarget = auth.me
    ? auth.canAccess('helm.read', {
        cluster: effectiveCluster,
        namespace: targetNs.trim(),
        scopeLevel: 'namespace',
      })
    : false

  const envHintsApi = useApi(
    () => getMarketClusterEnvHints(effectiveCluster || undefined),
    [effectiveCluster],
    {
      enabled: open && canMarketRead,
      resetKey: effectiveCluster || 'default',
    },
  )

  const chartDetailApi = useApi(
    () => getMarketChartDetail(detail!.app.id, chartVersion, effectiveVariant !== 'default' ? effectiveVariant : undefined),
    [detail?.app.id, chartVersion, effectiveVariant],
    {
      enabled: open && canMarketRead && Boolean(detail?.app.id && chartVersion),
      resetKey: `${detail?.app.id ?? ''}/${chartVersion}/${effectiveVariant}`,
    },
  )
  const loadingChartDefaults = chartDetailApi.loading && !chartDetailApi.data

  const loadedChartKey = chartDetailApi.data
    ? `${detail?.app.id ?? ''}:${chartVersion}:${effectiveVariant}:${mode}:${chartDetailApi.data.chart.version}`
    : ''
  if (loadedChartKey && prevLoadedChartKey !== loadedChartKey && chartDetailApi.data) {
    setPrevLoadedChartKey(loadedChartKey)
    const defYaml = chartDetailApi.data.default_values_yaml || ''
    setBaseValuesYaml(defYaml)
    setHooksInput(buildInitialHooksInput(chartDetailApi.data.chart.hooks_spec, envHintsApi.data))
    if (mode === 'install') {
      setValuesYaml(defYaml)
      const hint = parseDeployDefaultsHint(chartDetailApi.data.deploy_defaults)
      if (hint.namespace && !initialNamespace && !globalNs) setTargetNs(hint.namespace)
      if (hint.releaseName && !initialReleaseName) setReleaseName(hint.releaseName)
    } else if (mode === 'upgrade_image') {
      setValuesYaml(initialRelease?.values_yaml || '')
    } else if (!valuesYaml) {
      setValuesYaml(initialRelease?.values_yaml || defYaml)
    }
  }

  const envHintsReadyKey =
    envHintsApi.data && chartDetailApi.data?.chart.hooks_spec
      ? `${effectiveCluster}:${chartDetailApi.data.chart.version}:${effectiveVariant}`
      : ''
  if (envHintsReadyKey && prevEnvHintsKey !== envHintsReadyKey && envHintsApi.data) {
    setPrevEnvHintsKey(envHintsReadyKey)
    const spec = chartDetailApi.data?.chart.hooks_spec
    const hints = envHintsApi.data
    setHooksInput((prev) => {
      const next = { ...prev }
      if (spec?.flyway?.enabled && next.flyway && !next.flyway.tool_image?.trim()) {
        const opts = normalizeToolImageOptions(hints.tool_images, spec.flyway.tool_image_hint)
        if (opts[0]?.value) next.flyway = { ...next.flyway, tool_image: opts[0].value }
      }
      if (spec?.nacos?.enabled && next.nacos && (!next.nacos.servers || next.nacos.servers.length === 0)) {
        if (hints.detected_nacos_servers?.length) {
          next.nacos = { ...next.nacos, servers: [...hints.detected_nacos_servers] }
        }
      }
      return next
    })
  }

  const isCurrentTaskDone = Boolean(
    taskId &&
      taskState &&
      (taskState.id === taskId || taskState.task_id === taskId) &&
      isTerminalTaskStatus(taskState.status),
  )

  const pollTaskOnce = useCallback(async () => {
    if (!open || !taskId || !canHelmReadTarget || pollInFlightRef.current) return
    pollInFlightRef.current = true
    const activeTaskId = taskId
    try {
      const t = await getMarketTask(activeTaskId)
      observeOperation('helm', activeTaskId, t.status, t.progress_pct)
      if (activeTaskKeyRef.current !== activeTaskId) return
      setTaskState(t)
      if (t.status === 'succeeded' && completedTaskIdRef.current !== activeTaskId) {
        completedTaskIdRef.current = activeTaskId
        onFinishedRef.current?.()
      }
    } catch {
      // 瞬时错误交由下次可见轮询重试
    } finally {
      pollInFlightRef.current = false
    }
  }, [open, taskId, canHelmReadTarget])

  // Step 4: 进入任务或重新打开时立即拉取一次，并在切后台/卸载/终态时自动停止
  useEffect(() => {
    if (!open || !taskId || !canHelmReadTarget) {
      activeTaskKeyRef.current = ''
      pollInFlightRef.current = false
      return
    }
    let alive = true
    activeTaskKeyRef.current = taskId
    pollInFlightRef.current = true
    void getMarketTask(taskId)
      .then((t) => {
        observeOperation('helm', taskId, t.status, t.progress_pct)
        if (!alive) return
        setTaskState(t)
        if (t.status === 'succeeded' && completedTaskIdRef.current !== taskId) {
          completedTaskIdRef.current = taskId
          onFinishedRef.current?.()
        }
      })
      .catch(() => {
        // 瞬时错误交由下次可见轮询重试
      })
      .finally(() => {
        pollInFlightRef.current = false
      })
    return () => {
      alive = false
      activeTaskKeyRef.current = ''
      pollInFlightRef.current = false
    }
  }, [open, taskId, canHelmReadTarget])

  useVisibilityPoll(pollTaskOnce, 1500, {
    enabled: open && Boolean(taskId) && !isCurrentTaskDone && canHelmReadTarget,
  })

  function validateTarget(): boolean {
    setTargetTouched(true)
    if (targetNs.trim() && releaseName.trim()) return true
    const firstId = `${uid}-${targetNs.trim() ? 'rel' : 'ns'}`
    requestAnimationFrame(() => document.getElementById(firstId)?.focus())
    return false
  }

  async function runPreviewAndAdvance() {
    if (!detail) return
    if (!canHelmWriteTarget) {
      message.error('当前账号缺少目标集群/命名空间的 helm.write 权限')
      return
    }
    if (!validateTarget()) {
      setStep(0)
      return
    }
    const hooksSpec = chartDetailApi.data?.chart.hooks_spec ?? selectedVersionChart?.hooks_spec
    const hooksPayload = mode === 'upgrade_image' ? undefined : normalizeHooksPayload(hooksSpec, hooksInput)
    setPreviewLoading(true)
    setPreviewData(null)
    setEvictedError(null)
    try {
      const res = await previewMarketRelease({
        mode: mode as MarketDeployMode,
        cluster: effectiveCluster || undefined,
        namespace: targetNs.trim(),
        release_name: releaseName.trim(),
        app_id: detail.app.id,
        chart_version: chartVersion || undefined,
        variant: effectiveVariant && effectiveVariant !== 'default' ? effectiveVariant : undefined,
        image_id: mode === 'upgrade_image' ? imageId || undefined : undefined,
        auto_sync_all_images: mode !== 'upgrade_image' && chartImages.length > 1 ? true : undefined,
        rewrite_values_registry: rewriteValuesRegistry || undefined,
        values_yaml: mode === 'upgrade_image' ? undefined : valuesYaml,
        hooks: hooksPayload,
        update_image_on_chart_upgrade: mode === 'upgrade_chart' ? updateImageOnUpgrade : undefined,
        upgrade_crds: upgradeCrds,
        expected_revision: mode === 'install' ? undefined : initialRelease?.revision,
      })
      setPreviewData(res)
      setStep(2)
    } catch (e) {
      const msg = (e as Error).message || 'Dry-Run 预检失败'
      if (isEvictedArchiveError(e)) setEvictedError(msg)
      message.error(msg)
    } finally {
      setPreviewLoading(false)
    }
  }

  async function executeDeploy() {
    if (!detail || submitting) return
    if (!canHelmWriteTarget) {
      message.error('当前账号缺少目标集群/命名空间的 helm.write 权限')
      return
    }
    const hooksSpec = chartDetailApi.data?.chart.hooks_spec ?? selectedVersionChart?.hooks_spec
    const hooksPayload = mode === 'upgrade_image' ? undefined : normalizeHooksPayload(hooksSpec, hooksInput)
    setSubmitting(true)
    setEvictedError(null)
    try {
      const payload = {
        cluster: effectiveCluster || undefined,
        namespace: targetNs.trim(),
        release_name: releaseName.trim(),
        app_id: detail.app.id,
        chart_version: chartVersion || undefined,
        variant: effectiveVariant && effectiveVariant !== 'default' ? effectiveVariant : undefined,
        image_id: mode === 'upgrade_image' ? imageId || undefined : undefined,
        auto_sync_all_images: mode !== 'upgrade_image' && chartImages.length > 1 ? true : undefined,
        rewrite_values_registry: rewriteValuesRegistry || undefined,
        values_yaml: mode === 'upgrade_image' ? undefined : valuesYaml,
        hooks: hooksPayload,
        update_image_on_chart_upgrade: mode === 'upgrade_chart' ? updateImageOnUpgrade : undefined,
        upgrade_crds: upgradeCrds,
        atomic,
        expected_revision: mode === 'install' ? undefined : initialRelease?.revision,
      }
      const ref =
        mode === 'install'
          ? await installMarketRelease(payload)
          : mode === 'upgrade_image'
            ? await upgradeMarketImage(payload)
            : await upgradeMarketChart(payload)
      if (canHelmReadTarget && !isTerminalTaskStatus(ref.status)) {
        startOperation({
          kind: 'helm', id: ref.task_id, owner: auth.me?.user.id ?? '',
          cluster: effectiveCluster, namespace: payload.namespace,
          target: `${payload.namespace}/${payload.release_name}`,
          to: `/market/${encodeURIComponent(payload.app_id)}?task=${encodeURIComponent(ref.task_id)}`,
        })
      }
      setTaskState(null)
      setTaskId(ref.task_id)
      setStep(3)
    } catch (e) {
      const msg = (e as Error).message || '提交发布任务失败'
      if (isEvictedArchiveError(e)) setEvictedError(msg)
      message.error(msg)
    } finally {
      setSubmitting(false)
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
    message.info('请在应用详情页上传原离线包以补传恢复已淘汰的 S3 镜像归档')
  }

  const nsSelectOptions = useMemo(() => {
    const base = namespaceOptions.filter((n) => n.v).map((n) => ({ value: n.v, label: n.label }))
    const cur = targetNs.trim()
    if (cur && !base.some((o) => o.value === cur)) {
      return [{ value: cur, label: cur }, ...base]
    }
    return base
  }, [namespaceOptions, targetNs])

  const hasBlockingSchemaErrors = Boolean(previewData && previewData.schema_errors.length > 0)
  const hasEvictedPreviewImages = Boolean(
    previewData?.resolved_images?.some((im) => im.sync_source === 'evicted_unavailable'),
  )
  const taskEvictedError = Boolean(
    taskState?.status === 'failed' && taskState.error_text && isEvictedArchiveError(taskState.error_text),
  )
  const showEvictedAlert = Boolean(evictedError || hasEvictedPreviewImages || taskEvictedError)
  const isDone = isCurrentTaskDone
  const detailPending = detailLoading && !detail
  const upgradeTargetLocked = Boolean(initialRelease) && mode !== 'install'
  const variantLocked = Boolean(initialRelease?.variant) && mode !== 'install'
  const missingUpgradeImage = mode === 'upgrade_image' && !imageId

  const activeChartMeta = chartDetailApi.data?.chart ?? selectedVersionChart
  const envHints = envHintsApi.data
  const referencedScs = useMemo(() => {
    const set = new Set<string>(detectStorageClassesInYaml(valuesYaml))
    for (const sc of activeChartMeta?.preflight_spec?.detected_storage_classes ?? []) {
      if (sc.trim()) set.add(sc.trim())
    }
    return Array.from(set)
  }, [valuesYaml, activeChartMeta?.preflight_spec?.detected_storage_classes])

  const missingScs = useMemo(() => {
    if (!envHints || envHints.storage_classes.length === 0) return []
    const avail = new Set(envHints.storage_classes)
    return referencedScs.filter((sc) => !avail.has(sc))
  }, [envHints, referencedScs])

  const targetScValue =
    targetScOverride || envHints?.default_storage_class || envHints?.storage_classes?.[0] || ''
  const sourceRegistries = useMemo(
    () => activeChartMeta?.source_registries ?? [],
    [activeChartMeta?.source_registries],
  )
  const targetPullRegistry = envHints?.pull_registry?.trim() || ''
  const hasMismatchedRegistry = Boolean(
    targetPullRegistry &&
      sourceRegistries.some((sr) => sr && sr !== targetPullRegistry && valuesYaml.includes(sr)),
  )
  const detectedRbacResources = activeChartMeta?.preflight_spec?.detected_rbac_resources ?? []

  return (
    <ConfirmationDialog
      open={open}
      onClose={() => { if (!submitting) onClose() }}
      size="2xl"
      icon={<Rocket size={16} aria-hidden="true" />}
      title={`应用发布向导 · ${detail?.app.display_name || detail?.app.id || ''}`}
      footer={
        <div className="flex w-full items-center justify-between">
          <div>
            {step > 0 && step < 3 && (
              <CdsButton variant="secondary" size="md" icon={<ChevronLeft size={14} aria-hidden="true" />} onClick={() => setStep((s) => s - 1)}>
                上一步
              </CdsButton>
            )}
          </div>
          <div className="flex gap-2">
            <CdsButton variant="secondary" size="md" onClick={onClose} disabled={submitting}>
              {step === 3 && isDone ? '完成并关闭' : '关闭'}
            </CdsButton>
            {step === 0 && (
              <CdsButton variant="primary" size="md" disabled={detailPending || !detail || !canHelmWriteTarget || missingUpgradeImage} icon={<ChevronRight size={14} aria-hidden="true" />} onClick={() => { if (validateTarget()) setStep(1) }}>
                下一步：配置 Values
              </CdsButton>
            )}
            {step === 1 && (
              <CdsButton variant="primary" size="md" loading={previewLoading} disabled={loadingChartDefaults || !canHelmWriteTarget} icon={<ChevronRight size={14} aria-hidden="true" />} onClick={() => void runPreviewAndAdvance()}>
                Dry-Run 预检与 Diff
              </CdsButton>
            )}
            {step === 2 && (
              <CdsButton variant="primary" size="md" loading={submitting} disabled={hasBlockingSchemaErrors || hasEvictedPreviewImages || !canHelmWriteTarget} icon={<Rocket size={14} aria-hidden="true" />} onClick={() => void executeDeploy()}>
                确认执行发布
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
          allowJumpBack={step < 3}
          onStepChange={(idx) => {
            if (idx < step && step < 3) setStep(idx)
          }}
          steps={[
            { id: 'target', title: '目标与模式' },
            { id: 'values', title: 'Values 与镜像' },
            { id: 'diff', title: 'Dry-Run 对比' },
            { id: 'progress', title: '发布进度' },
          ]}
        />

        {detailPending ? (
          <SkeletonBlock rows={5} label="正在加载应用与默认配置元数据…" />
        ) : detailError && !detail ? (
          <ErrorState message={detailError} retry={onRetryDetail} />
        ) : !detail ? (
          <Alert tone="warning" showIcon title="暂未获取到应用详情，请重试或检查 market.read 权限" />
        ) : (
          <>
            {!canHelmWriteTarget && (
              <Alert tone="error" showIcon title={`当前账号缺少集群 ${effectiveCluster || '默认'} / 命名空间 ${targetNs || '未指定'} 的 helm.write 权限`} />
            )}
            {showEvictedAlert && (
              <Alert
                tone="error"
                showIcon
                title="镜像 S3 离线归档已淘汰 (MARKET_IMAGE_TAR_EVICTED / 410)"
                description={
                  evictedError ||
                  (taskEvictedError ? taskState?.error_text : '') ||
                  '目标或对等集群仓库未命中缓存，且原 S3 归档已按留存期清理。请补传原离线包触发 Rehydrate 恢复归档并重置留存期。'
                }
                action={
                  <WriteOnly perm="market.write" scopeLevel="platform">
                    <CdsButton variant="tinted" size="sm" icon={<CloudUpload size={14} aria-hidden="true" />} onClick={handleTriggerRehydrateUpload}>
                      补传离线包恢复
                    </CdsButton>
                  </WriteOnly>
                }
              />
            )}
            {step < 2 && mode !== 'upgrade_image' && detectedRbacResources.length > 0 && (
              <Alert
                tone="warning"
                showIcon
                title={auth.isSuperAdmin ? '包内清单包含 RBAC 权限资源（当前为超级管理员可部署）' : '包内清单包含 RBAC 权限资源，非超级管理员将被安全护栏拦截'}
                description={`检测到 ${detectedRbacResources.join('、')}；${auth.isSuperAdmin ? '执行 Dry-Run 与发布时将校验完整权限范围。' : '当前账号非超级管理员，Dry-Run 预检与发布将被安全策略拒绝，请联系超级管理员执行部署。'}`}
              />
            )}

            {step === 0 && (
              <div className="flex flex-col gap-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <SegmentedControl<'install' | 'upgrade_image' | 'upgrade_chart'>
                    value={mode}
                    onChange={(v) => setMode(v)}
                    options={[{ value: 'install', label: '全新安装' }, { value: 'upgrade_image', label: '仅升级镜像' }, { value: 'upgrade_chart', label: '升级 Chart 版本' }]}
                  />
                  <Tag tone={tagColorToTone('blue')}>目标集群：{effectiveCluster || '默认集群'}</Tag>
                </div>

                <div className="flex flex-wrap items-start gap-3">
                  <div className="min-w-0 flex-[1_1_200px]">
                    <label htmlFor={`${uid}-ns`} className={labelCls}>命名空间 (Namespace)</label>
                    <Combobox
                      id={`${uid}-ns`}
                      disabled={upgradeTargetLocked}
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
                  <div className="min-w-0 flex-[1_1_220px]">
                    <label htmlFor={`${uid}-rel`} className={labelCls}>Release 名称</label>
                    <Input
                      id={`${uid}-rel`}
                      disabled={upgradeTargetLocked}
                      value={releaseName}
                      onChange={(e) => setReleaseName(e.target.value)}
                      placeholder="如 nginx-proxy"
                      status={nameError ? 'error' : undefined}
                      aria-describedby={nameError ? `${uid}-rel-error` : undefined}
                    />
                    <FieldError id={`${uid}-rel-error`} className="mt-1">{nameError}</FieldError>
                  </div>
                </div>

                <div className="flex flex-wrap items-start gap-3">
                  {mode !== 'upgrade_image' && (
                    <div className="min-w-0 flex-[1_1_220px]">
                      <label htmlFor={`${uid}-ver`} className={labelCls}>目标 Chart 版本</label>
                      <Select
                        id={`${uid}-ver`}
                        value={chartVersion}
                        onValueChange={(v) => setChartVersion(v ?? '')}
                        options={uniqueVersionCharts.map((c) => ({ value: c.version, label: `${c.version} (App ${c.app_version || '—'})${c.status === 'deprecated' ? ' [已弃用]' : ''}` }))}
                      />
                    </div>
                  )}
                  {mode !== 'upgrade_image' && (versionVariants.length > 1 || versionVariants.some((v) => v.variant && v.variant !== 'default')) && (
                    <div className="min-w-0 flex-[1_1_240px]">
                      <span id={`${uid}-variant`} className={labelCls}>
                        部署变体 (Variant){variantLocked ? ' [已锁定]' : ''}
                      </span>
                      <div role="group" aria-labelledby={`${uid}-variant`}>
                        {versionVariants.length <= 4 ? (
                          <SegmentedControl<string>
                            value={effectiveVariant}
                            disabled={variantLocked}
                            onChange={setVariant}
                            options={versionVariants.map((v) => ({ value: v.variant || 'default', label: getVariantLabel(v.variant, v.variant_label) }))}
                          />
                        ) : (
                          <Select
                            aria-labelledby={`${uid}-variant`}
                            disabled={variantLocked}
                            value={effectiveVariant}
                            onValueChange={(v) => setVariant(v ?? '')}
                            options={versionVariants.map((v) => ({ value: v.variant || 'default', label: getVariantLabel(v.variant, v.variant_label) }))}
                          />
                        )}
                      </div>
                    </div>
                  )}
                  {mode === 'upgrade_image' && images.length > 0 ? (
                    <div className="min-w-0 flex-[1_1_280px]">
                      <label htmlFor={`${uid}-img`} className={labelCls}>目标镜像制品 (必选)</label>
                      <Select
                        id={`${uid}-img`}
                        value={imageId || null}
                        onValueChange={(v) => setImageId(v ?? '')}
                        options={images.map((im) => ({ value: im.id, label: `${im.image_name}:${im.image_tag} (${im.arch || 'amd64'})` }))}
                      />
                    </div>
                  ) : mode !== 'upgrade_image' && chartImages.length > 1 ? (
                    <div className={`${panelCls} flex min-w-0 flex-[1_1_280px] items-center px-3 py-2`}>
                      <span className="text-footnote text-[var(--cds-text-secondary)]">
                        发布时将自动并发同步全部 <Mono>{chartImages.length}</Mono> 个镜像并按渲染后工作负载自动重写地址
                      </span>
                    </div>
                  ) : mode !== 'upgrade_image' && chartImages.length === 1 ? (
                    <div className="min-w-0 flex-[1_1_280px]">
                      <span className={labelCls}>关联镜像制品</span>
                      <div className={`${panelCls} px-2.5 py-1.5`}>
                        <Mono style={{ fontSize: 12 }}>{chartImages[0].image_name}:{chartImages[0].image_tag} ({chartImages[0].arch || 'amd64'})</Mono>
                      </div>
                    </div>
                  ) : null}
                </div>

                <div className="flex flex-wrap gap-5 pt-1">
                  <div className="flex items-center gap-2">
                    <Switch size="sm" aria-labelledby={`${uid}-atomic`} checked={atomic} onCheckedChange={setAtomic} />
                    <span id={`${uid}-atomic`} className="text-footnote text-[var(--cds-text-secondary)]">失败自动回滚 (Atomic)</span>
                  </div>
                  {mode !== 'upgrade_image' && (
                    <div className="flex items-center gap-2">
                      <Switch size="sm" aria-labelledby={`${uid}-crds`} checked={upgradeCrds} onCheckedChange={setUpgradeCrds} />
                      <span id={`${uid}-crds`} className="text-footnote text-[var(--cds-text-secondary)]">同步应用 Chart CRD</span>
                    </div>
                  )}
                </div>
              </div>
            )}

            {step === 1 && (
              <div className="flex flex-col gap-3">
                {mode === 'upgrade_chart' && (
                  <div className={`${panelCls} flex items-center justify-between gap-3 px-3.5 py-2.5`}>
                    <div>
                      <div id={`${uid}-upd-img`} className="text-body font-medium text-[var(--cds-text-primary)]">Chart 升级时同步更新镜像版本</div>
                      <Text type="secondary" size="footnote">
                        关闭时保留线上当前镜像 tag，仅升级模板与其它配置；开启后将采用新 Chart 绑定的默认镜像
                      </Text>
                    </div>
                    <Switch aria-labelledby={`${uid}-upd-img`} checked={updateImageOnUpgrade} onCheckedChange={setUpdateImageOnUpgrade} />
                  </div>
                )}
                {mode === 'upgrade_image' ? (
                  <Alert tone="info" showIcon title="仅镜像热升级模式" description="将 100% 保留当前线上 Release 的全部自定义配置 (release.Config)，锁定现有 Chart 版本，仅原子替换目标镜像仓库与 Tag 后执行滚动发布。" />
                ) : loadingChartDefaults ? (
                  <div className="flex h-[340px] items-center justify-center"><Spinner size={24} /></div>
                ) : (
                  <>
                    <MarketClusterCompatAlert
                      envHints={envHints}
                      missingScs={missingScs}
                      targetScValue={targetScValue}
                      onTargetScChange={setTargetScOverride}
                      onReplaceStorageClass={() => {
                        setValuesYaml((prev) => replaceStorageClassInYaml(prev, missingScs, targetScValue))
                        message.success(`已将 StorageClass 替换为 ${targetScValue}`)
                      }}
                      hasMismatchedRegistry={hasMismatchedRegistry}
                      sourceRegistries={sourceRegistries}
                      targetPullRegistry={targetPullRegistry}
                      onRewriteRegistry={() => {
                        setValuesYaml((prev) => replaceRegistryPrefixInYaml(prev, sourceRegistries, targetPullRegistry))
                        setRewriteValuesRegistry(true)
                        message.success(`已改写 Values 仓库前缀为 ${targetPullRegistry}`)
                      }}
                    />
                    {activeChartMeta?.hooks_spec && (
                      <MarketHooksForm spec={activeChartMeta.hooks_spec} envHints={envHints} value={hooksInput} onChange={setHooksInput} cluster={effectiveCluster} namespace={targetNs} />
                    )}
                    <Suspense fallback={<div className="flex h-[340px] items-center justify-center"><Spinner size={24} /></div>}>
                      <YamlEditor filename="values.yaml" value={valuesYaml} originalValue={baseValuesYaml} onChange={setValuesYaml} height={340} />
                    </Suspense>
                  </>
                )}
              </div>
            )}

            {step === 2 && previewData && (
              <MarketDeployPreviewStep
                previewData={previewData}
                mode={mode}
                effectiveVariant={effectiveVariant}
                effectiveCluster={effectiveCluster}
                targetNs={targetNs}
                releaseName={releaseName}
                previewTab={previewTab}
                onPreviewTabChange={setPreviewTab}
              />
            )}

            {step === 3 && <MarketDeployProgressStep taskId={taskId} taskState={taskState} />}
          </>
        )}
      </div>
    </ConfirmationDialog>
  )
}
