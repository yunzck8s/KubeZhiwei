import { CircleAlert, CircleCheck, CircleX } from 'lucide-react'
import type { MarketPreviewResp, MarketReleaseTask } from '../../api/market'
import { CdsMetaGrid, SegmentedControl, StreamingDiffViewer } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Progress } from '../../components/ui/progress'
import { formatDiffSummary, getVariantLabel } from '../../lib/marketModel'
import { tagColorToTone } from './marketTagTone'
import { MarketPreviewHooksAndImages } from './MarketHooksForm'

export interface MarketDeployPreviewStepProps {
  previewData: MarketPreviewResp
  mode: string
  effectiveVariant: string
  effectiveCluster: string
  targetNs: string
  releaseName: string
  previewTab: 'values' | 'manifest'
  onPreviewTabChange: (v: 'values' | 'manifest') => void
}

/** 第 3 步「Dry-Run 对比」（来自 MarketDeployWizard 原 step === 2 块，直接用 shadcn 写） */
export function MarketDeployPreviewStep({ previewData, mode, effectiveVariant, effectiveCluster, targetNs, releaseName, previewTab, onPreviewTabChange }: MarketDeployPreviewStepProps) {
  const valuesDiffStats = formatDiffSummary(previewData.values_diff)
  const manifestDiffStats = formatDiffSummary(previewData.manifest_diff)
  return (
    <div className="flex flex-col gap-3">
      <CdsMetaGrid
        size="sm"
        columns={3}
        items={[
          { key: 'mode', label: '发布模式 / 变体', value: effectiveVariant !== 'default' ? `${mode} (${getVariantLabel(effectiveVariant)})` : mode, mono: true },
          { key: 'target', label: '目标 Release', value: `${effectiveCluster ? `${effectiveCluster}/` : ''}${targetNs}/${releaseName}`, mono: true },
          {
            key: 'image',
            label: '镜像解析摘要',
            value: (previewData.resolved_images?.length ?? 0) > 0
              ? `共 ${previewData.resolved_images!.length} 个容器镜像（重写 ${previewData.rewritten_image_count ?? 0} 个）`
              : previewData.target_image_ref || '保持现状',
            mono: true,
          },
        ]}
      />
      {(previewData.required_rbac_resources?.length ?? 0) > 0 && (
        <Alert tone="warning" showIcon title="清单包含 RBAC 权限资源（需超级管理员权限）" description={`检测到 ${previewData.required_rbac_resources!.join('、')}，普通命名空间管理员部署将被安全护栏拦截，请确认由超级管理员执行发布。`} />
      )}
      {previewData.schema_errors.length > 0 && (
        <Alert tone="error" showIcon title="Values Schema 校验未通过" description={previewData.schema_errors.join('；')} />
      )}
      {previewData.drift_warnings.length > 0 && (
        <Alert tone="warning" showIcon title="检测到线上资源漂移 (Live Drift)" description={previewData.drift_warnings.join('；')} />
      )}
      {previewData.preflight_checks.length > 0 && (
        <div className="flex flex-wrap gap-2">
          {previewData.preflight_checks.map((c, idx) => (
            <Tag
              key={`${c.name}-${idx}`}
              tone={c.status === 'pass' ? 'success' : c.status === 'warn' ? 'warning' : 'error'}
              icon={c.status === 'pass' ? <CircleCheck size={12} aria-hidden="true" /> : c.status === 'warn' ? <CircleAlert size={12} aria-hidden="true" /> : <CircleX size={12} aria-hidden="true" />}
            >
              {c.name}: {c.message}
            </Tag>
          ))}
        </div>
      )}
      <MarketPreviewHooksAndImages hookPreview={previewData.hook_preview} resolvedImages={previewData.resolved_images} />
      <div className="flex items-center justify-between gap-2">
        <SegmentedControl<'values' | 'manifest'>
          size="sm"
          value={previewTab}
          onChange={onPreviewTabChange}
          options={[
            { value: 'values', label: `Values Diff (${valuesDiffStats.summaryText})` },
            { value: 'manifest', label: `Manifest Diff (${manifestDiffStats.summaryText})` },
          ]}
        />
        {previewData.crd_diffs.length > 0 && <Tag tone={tagColorToTone('purple')}>CRD 变更：{previewData.crd_diffs.length} 项</Tag>}
      </div>
      <StreamingDiffViewer filename={previewTab === 'values' ? 'values.yaml (Diff)' : 'rendered-manifest.yaml (Diff)'} rawDiff={previewTab === 'values' ? previewData.values_diff : previewData.manifest_diff} maxHeight={340} />
    </div>
  )
}

export interface MarketDeployProgressStepProps {
  taskId: string
  taskState: MarketReleaseTask | null
}

/** 第 4 步「发布进度」（来自 MarketDeployWizard 原 step === 3 块） */
export function MarketDeployProgressStep({ taskId, taskState }: MarketDeployProgressStepProps) {
  return (
    <div className="flex flex-col gap-3">
      <CdsMetaGrid
        size="sm"
        columns={3}
        items={[
          { key: 'task_id', label: '任务 ID', value: taskId || '—', mono: true, copyText: taskId },
          { key: 'stage', label: '当前阶段', value: taskState?.stage || taskState?.status || 'pending' },
          { key: 'status', label: '任务状态', value: <Tag tone={taskState?.status === 'succeeded' ? 'success' : taskState?.status === 'failed' ? 'error' : 'info'}>{taskState?.status || 'running'}</Tag> },
        ]}
      />
      <Progress
        aria-label="发布进度"
        percent={taskState?.progress_pct ?? (taskState?.status === 'succeeded' ? 100 : 35)}
        status={taskState?.status === 'failed' ? 'exception' : taskState?.status === 'succeeded' ? 'success' : 'normal'}
      />
      {taskState?.error_text && <Alert tone="error" showIcon title="发布失败" description={taskState.error_text} />}
      <div className="cds-sandbox max-h-[260px] overflow-y-auto px-3.5 py-2.5 font-mono text-footnote text-[var(--cds-text-secondary)]">
        {(taskState?.logs ?? ['正在等待后台调度执行…']).map((line, i) => (
          <div key={i} className="leading-[1.55]">{line}</div>
        ))}
      </div>
    </div>
  )
}
