import { useMemo } from 'react'
import { CloudUpload, Trash2 } from 'lucide-react'
import type { MarketResolvedImage } from '../../api/market'
import type { MarketStackConflictMatch, MarketStackPreviewResp, MarketStackStepPreview } from '../../api/marketStack'
import { CdsButton, Mono, StatusDot, StreamingDiffViewer, WriteOnly } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Select } from '../../components/ui/select'
import { Switch } from '../../components/ui/switch'
import { tagColorToTone } from './marketTagTone'

const panelCls = 'rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)]'
function renderSyncSourceBadge(r: MarketResolvedImage) {
  switch (r.sync_source) {
    case 'target_cached':
      return <StatusDot kind="ready" label="仓库已命中" />
    case 's3_archive':
      return <StatusDot kind="ready" color="var(--cds-info)" pulse={false} label="S3 在库" />
    case 'registry_copy':
      return (
        <StatusDot
          kind="running"
          pulse={false}
          label={r.source_cluster ? `跨集群接力 (${r.source_cluster})` : '跨集群接力'}
        />
      )
    case 'evicted_unavailable':
      return <StatusDot kind="error" label="归档已淘汰需补传" />
    default:
      return <span className="text-caption text-[var(--cds-text-tertiary)]">—</span>
  }
}


const IMAGE_COLS: DataColumn<MarketResolvedImage>[] = [
  { key: 'workload', title: '工作负载 / 容器', width: 190, render: (_, r) => <Mono style={{ fontSize: 11 }}>{r.workload}/{r.container}</Mono> },
  {
    key: 'target_image',
    title: '目标镜像地址',
    render: (_, r) => (
      <Mono style={{ fontSize: 11, color: r.rewritten ? 'var(--cds-interact-text)' : 'var(--cds-text-secondary)' }}>
        {r.target_image}
      </Mono>
    ),
  },
  { key: 'sync_source', title: '来源 / 归档状态', width: 165, render: (_, r) => renderSyncSourceBadge(r) },
  {
    key: 'matched_by',
    title: '重写状态',
    width: 95,
    render: (_, r) => <Tag tone={r.rewritten ? tagColorToTone('blue') : 'neutral'}>{r.matched_by}</Tag>,
  },
]


export interface MarketStackPreviewPanelProps {
  uid: string
  previewData: MarketStackPreviewResp
  targetCluster: string
  targetNs: string
  isSuperAdmin: boolean
  evictedImages: MarketResolvedImage[]
  conditionalNotes: string[]
  hasWarnings: boolean
  ignoreWarnings: boolean
  onIgnoreWarningsChange: (v: boolean) => void
  selectedStepId: string
  onSelectedStepIdChange: (v: string) => void
  viewKind: 'diff' | 'manifest' | 'values'
  onViewKindChange: (v: 'diff' | 'manifest' | 'values') => void
  onCleanupConflict: (c: MarketStackConflictMatch) => void
  onRehydrate: () => void
}

export function MarketStackPreviewPanel({
  uid,
  previewData,
  targetCluster,
  targetNs,
  isSuperAdmin,
  evictedImages,
  conditionalNotes,
  hasWarnings,
  ignoreWarnings,
  onIgnoreWarningsChange,
  selectedStepId,
  onSelectedStepIdChange,
  viewKind: previewViewKind,
  onViewKindChange,
  onCleanupConflict,
  onRehydrate,
}: MarketStackPreviewPanelProps) {
  const conflicts = previewData.conflicts ?? []
  const enabledPreviewSteps = useMemo(() => previewData.steps.filter((s) => s.enabled), [previewData.steps])
  const activePreviewStep: MarketStackStepPreview | undefined = useMemo(
    () => enabledPreviewSteps.find((s) => s.step_id === selectedStepId) ?? enabledPreviewSteps[0],
    [enabledPreviewSteps, selectedStepId],
  )
  const previewDiffText = useMemo(() => {
    if (!activePreviewStep) return ''
    if (previewViewKind === 'manifest') return activePreviewStep.rendered_manifest ?? ''
    if (previewViewKind === 'values') return activePreviewStep.effective_values_yaml ?? ''
    return activePreviewStep.manifest_diff || activePreviewStep.rendered_manifest || ''
  }, [activePreviewStep, previewViewKind])

  return (    <div className="flex flex-col gap-3">
      {previewData.blocked && (
        <Alert
          tone="error"
          showIcon
          title="预检存在阻断项，禁止执行部署"
          description="请先解决下方标记为 fail 的集群准入、存量冲突或已淘汰镜像问题后重新预检。"
        />
      )}

      {conflicts.length > 0 && (
        <div className={`${panelCls} px-3 py-2.5`}>
          <div className="mb-2 text-footnote font-semibold text-[var(--cds-text-primary)]">
            存量 Release 冲突检查 (<Mono>{conflicts.length}</Mono>)
          </div>
          <div className="flex flex-col gap-2">
            {conflicts.map((c, idx) => {
              const rels = c.existing_releases?.length ? c.existing_releases : c.release_names ?? []
              return (
                <Alert
                  key={`${c.type}-${c.namespace}-${idx}`}
                  tone={c.action === 'block' ? 'error' : 'warning'}
                  showIcon
                  title={`${c.type || 'conflict'} · 命名空间 ${c.namespace || targetNs}`}
                  description={
                    <div className="flex flex-col gap-1">
                      <span>{c.message}</span>
                      {rels.length > 0 && (
                        <span className="text-caption text-[var(--cds-text-secondary)]">
                          冲突 Release：<Mono>{rels.join(', ')}</Mono>
                        </span>
                      )}
                    </div>
                  }
                  action={
                    c.allow_guided_cleanup ? (
                      <WriteOnly
                        perm="helm.write"
                        cluster={targetCluster}
                        namespace={c.namespace || targetNs}
                        scopeLevel="namespace"
                      >
                        <CdsButton
                          variant="danger"
                          size="sm"
                          icon={<Trash2 size={14} aria-hidden="true" />}
                          onClick={() => onCleanupConflict(c)}
                        >
                          清理冲突旧栈…
                        </CdsButton>
                      </WriteOnly>
                    ) : undefined
                  }
                />
              )
            })}
          </div>
        </div>
      )}

      {evictedImages.length > 0 && (
        <Alert
          tone="error"
          showIcon
          title={`存在 ${evictedImages.length} 个镜像的 S3 归档已淘汰且无可用集群源，无法继续部署`}
          description={`受影响镜像：${evictedImages.map((i) => `${i.workload}/${i.container} (${i.target_image})`).join('；')}`}
          action={
            <WriteOnly perm="market.write" scopeLevel="platform">
              <CdsButton
                variant="tinted"
                size="sm"
                icon={<CloudUpload size={14} aria-hidden="true" />}
                onClick={onRehydrate}
              >
                补传离线包恢复
              </CdsButton>
            </WriteOnly>
          }
        />
      )}

      {previewData.preflight_checks.length > 0 && (
        <div className="flex flex-col gap-1.5">
          {previewData.preflight_checks.map((c, idx) => (
            <Alert
              key={`${c.name}-${idx}`}
              tone={c.status === 'pass' ? 'success' : c.status === 'warn' ? 'warning' : 'error'}
              showIcon
              title={`${c.name}: ${c.message}`}
            />
          ))}
        </div>
      )}

      {(previewData.required_rbac_resources?.length ?? 0) > 0 && (
        <Alert
          tone="warning"
          showIcon
          title={
            isSuperAdmin
              ? '套装包含 RBAC / 集群级权限资源（当前为超级管理员可执行）'
              : '套装包含 RBAC 权限资源，非超级管理员将被安全护栏拦截'
          }
          description={`涉及资源：${previewData.required_rbac_resources.join('、')}`}
        />
      )}

      {conditionalNotes.length > 0 && (
        <div className={`${panelCls} px-3 py-2.5`}>
          <div className="mb-1.5 text-footnote font-semibold text-[var(--cds-text-primary)]">
            集群条件参数自动推导 (resolved_values_notes)
          </div>
          <div className="flex flex-wrap gap-1.5">
            {conditionalNotes.map((note, idx) => (
              <Tag key={idx} tone={tagColorToTone('cyan')}>
                <Mono style={{ fontSize: 11 }}>{note}</Mono>
              </Tag>
            ))}
          </div>
        </div>
      )}

      {previewData.warnings.length > 0 && (
        <Alert tone="warning" showIcon title="编排提示" description={previewData.warnings.join('；')} />
      )}

      {hasWarnings && !previewData.blocked && (
        <div className={`${panelCls} flex items-center justify-between gap-3 px-3 py-2`}>
          <span id={`${uid}-ack`} className="text-footnote text-[var(--cds-text-primary)]">
            请确认已知晓上述非阻断告警（如存量 Release 冲突或 RBAC 提示）后再继续部署
          </span>
          <Switch size="sm" aria-labelledby={`${uid}-ack`} checked={ignoreWarnings} onCheckedChange={onIgnoreWarningsChange} />
        </div>
      )}

      {previewData.resolved_images.length > 0 && (
        <DataTable<MarketResolvedImage>
          size="small"
          tableLayout="fixed"
          columns={IMAGE_COLS}
          data={previewData.resolved_images}
          pagination={false}
          scroll={{ y: 180 }}
        />
      )}

      {enabledPreviewSteps.length > 0 && (
        <div className="flex flex-col gap-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <span id={`${uid}-step-pick`} className="text-footnote text-[var(--cds-text-secondary)]">查看编排步骤清单：</span>
              <Select
                size="sm"
                className="w-[280px]"
                aria-labelledby={`${uid}-step-pick`}
                value={activePreviewStep?.step_id ?? null}
                onValueChange={(v) => onSelectedStepIdChange(v ?? '')}
                options={enabledPreviewSteps.map((s, idx) => ({ value: s.step_id, label: `${idx + 1}. ${s.step_id} (${s.step_type})` }))}
              />
            </div>
            <Select
              size="sm"
              className="w-[170px]"
              aria-label="预览内容"
              value={previewViewKind}
              onValueChange={(v) => onViewKindChange(v ?? 'diff')}
              options={[
                { value: 'diff', label: 'Manifest Diff' },
                { value: 'manifest', label: '渲染完整 Manifest' },
                { value: 'values', label: '有效 Values YAML' },
              ]}
            />
          </div>
          {activePreviewStep && (
            <StreamingDiffViewer
              filename={`${activePreviewStep.step_id} (${activePreviewStep.target_namespace})`}
              rawDiff={previewViewKind === 'diff' && activePreviewStep.manifest_diff ? previewDiffText : undefined}
              newText={previewViewKind !== 'diff' || !activePreviewStep.manifest_diff ? previewDiffText : undefined}
              maxHeight={320}
            />
          )}
        </div>
      )}
    </div>
  )
}
