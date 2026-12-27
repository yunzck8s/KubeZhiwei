import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { useWatch } from 'react-hook-form'
import { CloudUpload, Inbox, Info, Rocket, Square, Trash2 } from 'lucide-react'
import {
  MARKET_CHUNK_THRESHOLD_BYTES,
  uploadPackageSmart,
} from '../../api/market'
import type {
  MarketUploadResult as UploadResult,
  UploadProgressInfo,
} from '../../api/market'
import { ApiError } from '../../api/client'
import { CdsButton, ConfirmationDialog, CopyButton, Mono, SegmentedControl } from '../../components/ui'
import { HaloDropzone } from '../../components/motion/HaloDropzone'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { FieldError } from '../../components/ui/field'
import { Form, FormField, useZodForm } from '../../components/ui/form'
import { Input } from '../../components/ui/input'
import { Progress } from '../../components/ui/progress'
import { Select } from '../../components/ui/select'
import { Switch } from '../../components/ui/switch'
import { useMessage } from '../../components/ui/use-message'
import { formatBytes } from '../../lib/format'
import {
  classifyPackageFileKind,
  getParseStageLabel,
  readUploadResumeRecord,
} from '../../lib/marketModel'
import { tagColorToTone } from './marketTagTone'
import { MarketUploadResult } from './MarketUploadResult'
import {
  UPLOAD_FORM_DEFAULTS,
  checkArchiveFileOnSelect,
  uploadFormSchema,
} from './marketUploadSchema'
import type { UploadFormValues, UploadMode } from './marketUploadSchema'

export interface MarketUploadModalProps {
  open: boolean
  presetAppId?: string
  onClose: () => void
  onUploaded: (res: UploadResult) => void
  onQuickDeploy?: (res: UploadResult) => void
}

const CATEGORY_OPTIONS = [
  { value: 'gateway', label: '网关 / 入口' },
  { value: 'middleware', label: '中间件' },
  { value: 'observability', label: '可观测性' },
  { value: 'business', label: '业务应用' },
  { value: 'infra', label: '基础设施' },
]
const APP_TYPE_OPTIONS = [
  { value: 'bundle', label: '离线完整包 (Chart/YAML+镜像)' },
  { value: 'helm', label: 'Helm Chart (.tgz)' },
  { value: 'image', label: '纯镜像更新包 (.tar)' },
  { value: 'tool_image', label: '独立工具镜像 (.tar，如 Flyway)' },
]
// Select 的 value 不用空串：「自动识别」在界面里用 'auto'，进出表单时换成原来的 ''
const RUNTIME_OPTIONS = [
  { value: 'auto', label: '自动识别' },
  { value: 'k8s', label: '容器应用 (k8s)' },
  { value: 'binary', label: '宿主机二进制 (binary)' },
  { value: 'tool_image', label: '独立工具镜像 (tool_image)' },
]

const labelCls = 'mb-1 block text-caption text-[var(--cds-text-secondary)]'
const panelCls = 'rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)]'

export function MarketUploadModal({
  open,
  presetAppId,
  onClose,
  onUploaded,
  onQuickDeploy,
}: MarketUploadModalProps) {
  const message = useMessage()
  const abortRef = useRef<AbortController | null>(null)
  const uploadingRef = useRef(false)
  const archiveInputRef = useRef<HTMLInputElement | null>(null)
  const chartInputRef = useRef<HTMLInputElement | null>(null)
  const imageInputRef = useRef<HTMLInputElement | null>(null)

  const form = useZodForm(uploadFormSchema, {
    mode: 'onSubmit',
    shouldFocusError: false,
    defaultValues: { ...UPLOAD_FORM_DEFAULTS, appId: presetAppId ?? '' },
  })
  const { errors, isSubmitted } = form.formState
  const [mode, archiveFile, chartFile, imageFiles, appType, runtimeType, dryRun] = useWatch({
    control: form.control,
    name: ['mode', 'archiveFile', 'chartFile', 'imageFiles', 'appType', 'runtimeType', 'dryRun'],
  })
  const [dragOver, setDragOver] = useState(false)
  const errIdBase = useId()
  const archiveErrId = `${errIdBase}-archive-error`
  const chartErrId = `${errIdBase}-chart-error`
  const imagesErrId = `${errIdBase}-images-error`

  const syncKey = `${open ? '1' : '0'}:${presetAppId ?? ''}`
  const [prevSyncKey, setPrevSyncKey] = useState(syncKey)
  const [uploading, setUploading] = useState(false)
  const [progress, setProgress] = useState<UploadProgressInfo | null>(null)
  const [errorInfo, setErrorInfo] = useState<{ status?: number; msg: string } | null>(null)
  const [result, setResult] = useState<UploadResult | null>(null)
  const [resultWasDryRun, setResultWasDryRun] = useState(false)
  const [lintHintOpen, setLintHintOpen] = useState(false)

  if (prevSyncKey !== syncKey) {
    setPrevSyncKey(syncKey)
    if (open) {
      setProgress(null)
      setErrorInfo(null)
      setResult(null)
      setResultWasDryRun(false)
    }
  }

  // 打开 / 换预设应用时重置表单：文件、应用 ID、包类型、运行形态、变体、Chart 路径、变更说明、Dry-Run 回到初始，
  // 模式、展示名称、分类保留上次的值（与迁移前一致）
  useLayoutEffect(() => {
    if (!open) return
    const { mode: m, displayName, category } = form.getValues()
    form.reset({ ...UPLOAD_FORM_DEFAULTS, mode: m, displayName, category, appId: presetAppId ?? '' })
    // eslint-disable-next-line react-hooks/exhaustive-deps -- form 引用稳定，只在打开 / 预设变化时重置
  }, [open, presetAppId])

  useEffect(() => {
    return () => {
      abortRef.current?.abort()
    }
  }, [])

  function handleAbort() {
    abortRef.current?.abort()
  }

  function handleClose() {
    if (uploading || uploadingRef.current) return
    onClose()
  }

  function clearOutcome() {
    setResult(null)
    setResultWasDryRun(false)
    setErrorInfo(null)
    setProgress(null)
  }

  function selectArchiveFile(f: File | null) {
    if (f) {
      const bad = checkArchiveFileOnSelect(f)
      if (bad) {
        form.setError('archiveFile', { type: 'manual', message: bad })
        return
      }
    }
    form.setValue('archiveFile', f, { shouldValidate: isSubmitted })
    if (!isSubmitted) form.clearErrors('archiveFile')
    clearOutcome()
  }

  async function handleStartUpload(values: UploadFormValues) {
    if (uploading || uploadingRef.current) return
    const { mode: m, archiveFile: arch, chartFile: chart, imageFiles: imgs } = values
    const totalSize =
      m === 'archive'
        ? arch?.size ?? 1
        : (chart?.size ?? 0) + imgs.reduce((acc, f) => acc + f.size, 0) || 1
    const isDryRun = values.dryRun
    const controller = new AbortController()
    abortRef.current = controller
    uploadingRef.current = true
    setUploading(true)
    setErrorInfo(null)
    setResult(null)
    setResultWasDryRun(false)
    setProgress({ loaded: 0, total: totalSize, percent: 0, phase: 'uploading' })

    try {
      const res = await uploadPackageSmart({
        file: m === 'archive' ? arch ?? undefined : undefined,
        chart: m === 'split' ? chart ?? undefined : undefined,
        images: m === 'split' ? imgs : undefined,
        meta: {
          app_id: values.appId.trim() || undefined,
          display_name: values.displayName.trim() || undefined,
          category: values.category.trim() || undefined,
          app_type: values.appType.trim() || undefined,
          runtime_type: values.runtimeType.trim() || (values.appType === 'tool_image' ? 'tool_image' : undefined),
          variant: values.variant.trim() || undefined,
          chart_path: values.chartPath.trim() || undefined,
          changelog: values.changelog.trim() || undefined,
          source_system: 'web_ui',
          dry_run: isDryRun,
        },
        onProgress: setProgress,
        signal: controller.signal,
      })
      setResult(res)
      setResultWasDryRun(isDryRun)
      const isRehydratedRes = !isDryRun && (res.outcome === 'rehydrated' || (res.rehydrated_count ?? 0) > 0)
      message.success(
        isDryRun
          ? '预解析校验完成（Dry-Run 未入库）'
          : isRehydratedRes
            ? `已补传恢复 ${res.rehydrated_count ?? ''} 个镜像的 S3 归档并重置留存期`
            : '应用包解析并入库成功',
      )
      if (!isDryRun) onUploaded(res)
    } catch (err) {
      setProgress(null)
      if (err instanceof DOMException && err.name === 'AbortError') {
        setErrorInfo({ msg: '已取消上传并清理暂存分片' })
      } else if (err instanceof ApiError) {
        setErrorInfo({ status: err.status, msg: err.message })
      } else {
        setErrorInfo({ msg: (err as Error)?.message || '上传失败' })
      }
    } finally {
      uploadingRef.current = false
      setUploading(false)
      abortRef.current = null
    }
  }

  const archiveKind = archiveFile ? classifyPackageFileKind(archiveFile.name) : null
  const useChunked = Boolean(mode === 'archive' && archiveFile && archiveFile.size > MARKET_CHUNK_THRESHOLD_BYTES)
  const storedResume =
    useChunked && archiveFile && typeof window !== 'undefined'
      ? readUploadResumeRecord(window.localStorage, archiveFile.name, archiveFile.size)
      : null
  const canQuickDeploy = Boolean(
    result &&
      !resultWasDryRun &&
      onQuickDeploy &&
      result.runtime_type !== 'binary' &&
      result.runtime_type !== 'tool_image',
  )
  const fileErr = (name: 'archiveFile' | 'chartFile' | 'imageFiles') => errors[name]?.message
  // 应用 ID 的错误取决于包类型 / 运行形态 / 模式，RHF 只重验被改的字段，提交过一次后要手动重验
  const revalidateAppId = () => {
    if (form.formState.isSubmitted) void form.trigger('appId')
  }

  return (
    <ConfirmationDialog
      open={open}
      onClose={handleClose}
      size="xl"
      icon={<CloudUpload size={16} aria-hidden="true" />}
      title="上传离线应用包 / Helm Chart / 镜像制品"
      description="支持整包 .tar.gz / .tar.xz（自动识别 bundle.yaml、Chart、images/*.tar 与 deploy.json，忽略 *.sh）、标准 .tgz、纯镜像 .tar 或拆分上传；超过 50 MB 自动启用 16 MB 3 并发分片断点续传。"
      footer={
        <div className="flex w-full items-center justify-between">
          <div>
            {uploading && (
              <CdsButton variant="danger" size="md" icon={<Square size={14} aria-hidden="true" />} onClick={handleAbort}>
                取消上传
              </CdsButton>
            )}
          </div>
          <div className="flex gap-2">
            <CdsButton variant="secondary" size="md" onClick={handleClose} disabled={uploading}>
              {result ? '关闭' : '取消'}
            </CdsButton>
            {canQuickDeploy && result && onQuickDeploy && (
              <CdsButton
                variant="primary"
                size="md"
                icon={<Rocket size={14} aria-hidden="true" />}
                onClick={() => onQuickDeploy(result)}
              >
                立即部署 / 升级
              </CdsButton>
            )}
            {(!result || resultWasDryRun || dryRun) && (
              <CdsButton
                variant="primary"
                size="md"
                loading={uploading}
                disabled={uploading}
                icon={<CloudUpload size={14} aria-hidden="true" />}
                onClick={() => void form.handleSubmit(handleStartUpload)()}
              >
                {dryRun ? '预检解析 (Dry-Run)' : '开始上传'}
              </CdsButton>
            )}
          </div>
        </div>
      }
    >
      <Form form={form} onSubmit={handleStartUpload} className="gap-3.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <SegmentedControl<UploadMode>
            size="sm"
            value={mode}
            disabled={uploading}
            onChange={(v) => {
              form.setValue('mode', v, { shouldValidate: isSubmitted })
              form.clearErrors(['archiveFile', 'chartFile', 'imageFiles'])
              revalidateAppId()
            }}
            options={[
              { value: 'archive', label: '单包上传 (.tar.gz / .tar.xz / .tgz / .tar)' },
              { value: 'split', label: '拆分上传 (Chart + 镜像)' },
            ]}
          />
          <div className="flex items-center gap-3">
            <CdsButton
              size="xs"
              variant="ghost"
              icon={<Info size={14} aria-hidden="true" />}
              aria-expanded={lintHintOpen}
              onClick={() => setLintHintOpen((v) => !v)}
              style={{ color: 'var(--cds-interact-text)' }}
            >
              {lintHintOpen ? '收起打包规范提示' : '打包规范与本地自检'}
            </CdsButton>
            <div className="flex items-center gap-1.5">
              <span id="market-upload-dryrun" className="text-footnote text-[var(--cds-text-secondary)]">仅预检不入库 (Dry-Run)</span>
              <Switch
                size="sm"
                aria-labelledby="market-upload-dryrun"
                checked={dryRun}
                disabled={uploading}
                onCheckedChange={(v) => form.setValue('dryRun', v)}
              />
            </div>
          </div>
        </div>

        <div className="cds-grid-collapse" data-open={lintHintOpen ? 'true' : 'false'}>
          <div className="cds-grid-collapse-inner">
            <div className={`${panelCls} px-3 py-2.5 text-footnote text-[var(--cds-text-secondary)]`}>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span>
                  交付包规范：<Mono>docs/market-bundle-spec.md</Mono> · 上传前可先本地执行零依赖静态校验：
                </span>
                <span className="cds-copy-trigger" style={{ gap: 6 }}>
                  <Mono style={{ color: 'var(--cds-text-primary)' }}>
                    node scripts/kubea-bundle-lint.mjs &lt;bundle-path&gt;
                  </Mono>
                  <CopyButton text="node scripts/kubea-bundle-lint.mjs " size="xxs" iconOnly />
                </span>
              </div>
            </div>
          </div>
        </div>

        {mode === 'archive' ? (
          <div>
            <div
              role="button"
              tabIndex={uploading ? -1 : 0}
              aria-label="选择或拖拽离线应用包"
              aria-describedby={fileErr('archiveFile') ? archiveErrId : undefined}
              onKeyDown={(e) => {
                if (!uploading && (e.key === 'Enter' || e.key === ' ')) {
                  e.preventDefault()
                  archiveInputRef.current?.click()
                }
              }}
              onDragOver={(e) => {
                e.preventDefault()
                if (!uploading) setDragOver(true)
              }}
              onDragLeave={() => setDragOver(false)}
              onDrop={(e) => {
                e.preventDefault()
                setDragOver(false)
                if (uploading) return
                const dropped = e.dataTransfer.files?.[0]
                if (dropped) selectArchiveFile(dropped)
              }}
              onClick={() => {
                if (!uploading) archiveInputRef.current?.click()
              }}
              className={`${uploading ? 'cursor-not-allowed' : 'cursor-pointer'} relative overflow-hidden px-[18px] py-[22px] text-center transition-[background-color,box-shadow,transform] duration-[180ms] ease-[var(--ease-out)] ${dragOver ? 'scale-[1.008] ring-2 ring-[color-mix(in_srgb,var(--cds-interact)_60%,transparent)]' : 'hover:ring-1 hover:ring-[color-mix(in_srgb,var(--cds-interact)_30%,transparent)]'}`}
              style={{
                borderRadius: 'var(--cds-radius-bento, 16px)',
                background: dragOver
                  ? 'radial-gradient(circle at 50% 0%, color-mix(in srgb, var(--cds-interact) 16%, transparent), var(--cds-surface-3) 72%)'
                  : 'var(--cds-surface-3)',
                boxShadow: dragOver
                  ? 'inset 0 0 0 1px var(--cds-interact), 0 0 24px color-mix(in srgb, var(--cds-interact) 18%, transparent)'
                  : fileErr('archiveFile')
                    ? 'inset 0 0 0 1px var(--cds-error)'
                    : 'var(--cds-sandbox-shadow)',
              }}
            >
              <input
                ref={archiveInputRef}
                type="file"
                accept=".tar.gz,.tgz,.tar,.tar.xz,.txz"
                className="hidden"
                tabIndex={-1}
                aria-hidden="true"
                onChange={(e) => {
                  const f = e.target.files?.[0] ?? null
                  e.target.value = ''
                  selectArchiveFile(f)
                }}
              />
              <HaloDropzone
                active={dragOver}
                title="松开以选择离线应用包"
                description="支持 .tar.gz / .tar.xz 整包、.tgz Chart 与 .tar 镜像包"
              />
              <Inbox size={26} aria-hidden="true" className="mx-auto mb-1.5 text-[var(--cds-interact-text)]" />
              {archiveFile ? (
                <div className="flex flex-col items-center gap-1">
                  <Mono className="font-semibold" style={{ fontSize: 13, color: 'var(--cds-text-primary)' }}>
                    {archiveFile.name}
                  </Mono>
                  <div className="flex flex-wrap items-center justify-center gap-1.5">
                    <Tag>{formatBytes(archiveFile.size)}</Tag>
                    <Tag tone={tagColorToTone('blue')}>
                      {archiveKind === 'bundle_tar_gz'
                        ? '完整离线包 (.tar.gz / .tar.xz)'
                        : archiveKind === 'chart_tgz'
                          ? 'Helm Chart (.tgz)'
                          : archiveKind === 'image_tar'
                            ? '纯镜像包 (.tar)'
                            : '未知格式'}
                    </Tag>
                    {useChunked && <Tag tone={tagColorToTone('cyan')}>自动启用 16 MB · 3 并发分片续传</Tag>}
                    {storedResume && <Tag tone={tagColorToTone('geekblue')}>检测到断点会话，将自动续传</Tag>}
                  </div>
                </div>
              ) : (
                <div>
                  <div className="text-body font-medium text-[var(--cds-text-primary)]">
                    拖拽文件到此处，或点击选择离线应用包
                  </div>
                  <div className="mt-1 text-footnote text-[var(--cds-text-tertiary)]">
                    支持 .tar.gz / .tar.xz 离线整包（含多组件 Stack 套装），以及独立 .tgz / .tar 文件
                  </div>
                </div>
              )}
            </div>
            <FieldError id={archiveErrId} className="mt-1">{fileErr('archiveFile')}</FieldError>
          </div>
        ) : (
          <div className={`${panelCls} flex flex-col gap-2.5 p-3`}>
            <div>
              <div className="flex items-center justify-between gap-2">
                <span className="text-footnote text-[var(--cds-text-secondary)]">
                  Helm Chart (.tgz)：{chartFile ? <Mono>{chartFile.name} ({formatBytes(chartFile.size)})</Mono> : '未选择'}
                </span>
                <div className="flex gap-1.5">
                  <input
                    ref={chartInputRef}
                    type="file"
                    accept=".tgz,.tar.gz"
                    className="hidden"
                    tabIndex={-1}
                    aria-hidden="true"
                    onChange={(e) => {
                      const f = e.target.files?.[0] ?? null
                      e.target.value = ''
                      form.setValue('chartFile', f, { shouldValidate: isSubmitted })
                      clearOutcome()
                    }}
                  />
                  <CdsButton size="xs" disabled={uploading} aria-describedby={fileErr('chartFile') ? chartErrId : undefined} onClick={() => chartInputRef.current?.click()}>
                    选择 Chart
                  </CdsButton>
                  {chartFile && (
                    <CdsButton
                      size="xs"
                      aria-label="清除 Chart 文件"
                      icon={<Trash2 size={14} aria-hidden="true" />}
                      disabled={uploading}
                      onClick={() => {
                        form.setValue('chartFile', null, { shouldValidate: isSubmitted })
                        clearOutcome()
                      }}
                    />
                  )}
                </div>
              </div>
              <FieldError id={chartErrId} className="mt-1">{fileErr('chartFile')}</FieldError>
            </div>
            <div>
              <div className="flex items-center justify-between gap-2">
                <span className="text-footnote text-[var(--cds-text-secondary)]">
                  离线镜像 (.tar / .tar.gz / .tgz / .tar.xz，可多选)：{imageFiles.length > 0 ? `已选 ${imageFiles.length} 个` : '未选择'}
                </span>
                <div className="flex gap-1.5">
                  <input
                    ref={imageInputRef}
                    type="file"
                    accept=".tar,.tar.gz,.tgz,.tar.xz,.txz"
                    multiple
                    className="hidden"
                    tabIndex={-1}
                    aria-hidden="true"
                    onChange={(e) => {
                      const files = Array.from(e.target.files ?? [])
                      e.target.value = ''
                      form.setValue('imageFiles', files, { shouldValidate: isSubmitted })
                      clearOutcome()
                    }}
                  />
                  <CdsButton size="xs" disabled={uploading} aria-describedby={fileErr('imageFiles') ? imagesErrId : undefined} onClick={() => imageInputRef.current?.click()}>
                    选择镜像 Tar
                  </CdsButton>
                  {imageFiles.length > 0 && (
                    <CdsButton
                      size="xs"
                      aria-label="清除镜像文件"
                      icon={<Trash2 size={14} aria-hidden="true" />}
                      disabled={uploading}
                      onClick={() => {
                        form.setValue('imageFiles', [], { shouldValidate: isSubmitted })
                        clearOutcome()
                      }}
                    />
                  )}
                </div>
              </div>
              <FieldError id={imagesErrId} className="mt-1">{fileErr('imageFiles')}</FieldError>
            </div>
          </div>
        )}

        <div className="flex flex-wrap items-start gap-2.5">
          <div className="min-w-0 flex-[1_1_180px]">
            <FormField<UploadFormValues, 'appId'>
              name="appId"
              render={({ field, controlProps }) => (
                <>
                  <label htmlFor={controlProps.id} className={labelCls}>
                    应用 ID ({appType === 'image' && runtimeType !== 'tool_image' ? '纯镜像更新必填' : '可选，自动推导'})
                  </label>
                  <Input {...controlProps} {...field} disabled={uploading} placeholder="如 nginx-proxy / flyway" />
                </>
              )}
            />
          </div>
          <div className="min-w-0 flex-[1_1_180px]">
            <FormField<UploadFormValues, 'displayName'>
              name="displayName"
              render={({ field, controlProps }) => (
                <>
                  <label htmlFor={controlProps.id} className={labelCls}>展示名称 (可选)</label>
                  <Input {...controlProps} {...field} disabled={uploading} placeholder="如 Nginx 网关代理" />
                </>
              )}
            />
          </div>
          <div className="min-w-0 flex-[1_1_150px]">
            <FormField<UploadFormValues, 'category'>
              name="category"
              render={({ field, controlProps }) => (
                <>
                  <label htmlFor={controlProps.id} className={labelCls}>分类</label>
                  <Select id={controlProps.id} value={field.value} disabled={uploading} onValueChange={(v) => field.onChange(v ?? '')} options={CATEGORY_OPTIONS} />
                </>
              )}
            />
          </div>
        </div>

        <div className="flex flex-wrap items-start gap-2.5">
          <div className="min-w-0 flex-[1_1_160px]">
            <FormField<UploadFormValues, 'appType'>
              name="appType"
              render={({ field, controlProps }) => (
                <>
                  <label htmlFor={controlProps.id} className={labelCls}>包类型</label>
                  <Select
                    id={controlProps.id}
                    value={field.value}
                    disabled={uploading}
                    onValueChange={(v) => {
                      const next = v ?? ''
                      field.onChange(next)
                      if (next === 'tool_image') form.setValue('runtimeType', 'tool_image')
                      else if (runtimeType === 'tool_image') form.setValue('runtimeType', '')
                      revalidateAppId()
                    }}
                    options={APP_TYPE_OPTIONS}
                  />
                </>
              )}
            />
          </div>
          <div className="min-w-0 flex-[1_1_150px]">
            <FormField<UploadFormValues, 'runtimeType'>
              name="runtimeType"
              render={({ field, controlProps }) => (
                <>
                  <label htmlFor={controlProps.id} className={labelCls}>运行形态 (runtime_type)</label>
                  <Select
                    id={controlProps.id}
                    value={field.value || 'auto'}
                    disabled={uploading}
                    onValueChange={(v) => {
                      field.onChange(!v || v === 'auto' ? '' : v)
                      revalidateAppId()
                    }}
                    options={RUNTIME_OPTIONS}
                  />
                </>
              )}
            />
          </div>
          <div className="min-w-0 flex-[1_1_170px]">
            <FormField<UploadFormValues, 'chartPath'>
              name="chartPath"
              render={({ field, controlProps }) => (
                <>
                  <label htmlFor={controlProps.id} className={labelCls}>Chart 路径 / 变体 (可选)</label>
                  <Input {...controlProps} {...field} disabled={uploading} placeholder="留空自动发现 single/cluster" />
                </>
              )}
            />
          </div>
          <div className="min-w-0 flex-[1_1_170px]">
            <FormField<UploadFormValues, 'changelog'>
              name="changelog"
              render={({ field, controlProps }) => (
                <>
                  <label htmlFor={controlProps.id} className={labelCls}>变更说明 (可选)</label>
                  <Input {...controlProps} {...field} disabled={uploading} placeholder="如 升级 openresty 1.31.9-otel-lua" />
                </>
              )}
            />
          </div>
        </div>

        {progress && (uploading || result) && (
          <div className={`${panelCls} px-3 py-2.5`}>
            <div className="mb-1 flex items-center justify-between">
              <span className="text-footnote text-[var(--cds-text-secondary)]">
                {progress.phase === 'uploading'
                  ? progress.totalParts
                    ? `正在 3 并发分片上传 (${progress.currentPart ?? 0}/${progress.totalParts})${progress.resumedParts ? ` · 已断点续传 ${progress.resumedParts} 片` : ''}`
                    : '正在上传应用包…'
                  : progress.phase === 'assembling'
                    ? '服务端正在合并分片…'
                    : getParseStageLabel(progress.stage)}
              </span>
              <Mono style={{ fontSize: 12 }}>{progress.percent}%</Mono>
            </div>
            <Progress percent={progress.percent} aria-label="上传进度" />
          </div>
        )}

        {errorInfo && (
          <Alert
            tone="error"
            showIcon
            title={errorInfo.status === 409 ? '版本或镜像摘要冲突 (409 Conflict)' : '上传解析失败'}
            description={
              <div className="flex flex-col gap-1.5">
                <span>{errorInfo.msg}</span>
                {errorInfo.status === 409 && (
                  <span className="text-footnote text-[var(--cds-text-secondary)]">
                    处理指引：1) 若修改了 Chart 模板或非镜像 values，请递增 Chart.yaml 的 version（SemVer）；2) 若仅更新镜像但沿用了已有 tag，因集群可能使用 IfNotPresent 缓存，请先为镜像赋予新的 image tag 再打包上传。
                  </span>
                )}
              </div>
            }
          />
        )}

        {result && <MarketUploadResult result={result} resultWasDryRun={resultWasDryRun} />}
      </Form>
    </ConfirmationDialog>
  )
}
