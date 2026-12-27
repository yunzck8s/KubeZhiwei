import { useState } from 'react'
import type { ReactNode } from 'react'
import * as yaml from 'js-yaml'
import { Badge } from '../../components/ui/badge'
import { NumberInput } from '../../components/ui/number-input'
import { Switch } from '../../components/ui/switch'
import {
  CdsButton,
  CdsMetaGrid,
  ConfirmationDialog,
  EmptyState,
  ErrorState,
  Loading,
  Mono,
  StreamingDiffViewer,
  WriteOnly,
  useCdsConfirm,
} from '../../components/ui'
import { useApi } from '../../hooks/useApi'
import { getDeploymentRevisions, getHpa } from '../../api/k8s'
import type { HpaView, RevisionInfo } from '../../api/types'
import { age, formatDateTime } from '../../lib/format'

// ============================ 弹性伸缩 (手动副本扩缩 + HPA) Tab ============================
export function HpaSection({
  name,
  namespace,
  cluster,
  tick,
  refreshToken,
  busy,
  onSave,
  onDelete,
  onOpenScale,
  currentReplicas,
}: {
  name: string
  namespace: string
  cluster: string
  tick: number
  refreshToken: number
  busy: boolean
  onSave: (v: { minReplicas: number; maxReplicas: number; targetCpu: number; targetMemory: number }) => void
  onDelete: () => void
  onOpenScale?: () => void
  currentReplicas?: number
}) {
  const hpa = useApi(
    () => getHpa(name, namespace, cluster),
    [name, namespace, cluster, tick, refreshToken],
    { resetKey: `${cluster}/${namespace}/${name}` },
  )
  const confirm = useCdsConfirm()
  const data = hpa.data as HpaView | null
  const [enabled, setEnabled] = useState(false)
  const [form, setForm] = useState({ minReplicas: 2, maxReplicas: 6, targetCpu: 70, targetMemory: 0 })
  const [hpaSrc, setHpaSrc] = useState(data)
  if (data !== hpaSrc) {
    setHpaSrc(data)
    setEnabled(data?.exists ?? false)
    if (data?.exists) {
      setForm({
        minReplicas: data.minReplicas || 1,
        maxReplicas: data.maxReplicas || 1,
        targetCpu: data.targetCpu,
        targetMemory: data.targetMemory,
      })
    }
  }

  const num = (k: keyof typeof form) => (v: number | null) => setForm((f) => ({ ...f, [k]: v ?? 0 }))

  return (
    <div className="flex flex-col gap-4">
      {onOpenScale && (
        <div style={{ borderRadius: 10, padding: '14px 16px', background: 'var(--cds-surface-1)' }}>
          <div className="flex items-center justify-between gap-3 flex-wrap">
            <div>
              <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-text-primary)' }}>手动副本扩缩容</div>
              <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
                当前期望副本数：<Mono style={{ fontWeight: 600 }}>{currentReplicas ?? 0}</Mono>（若已启用 HPA，控制器将在最小与最大副本区间内自动覆盖手动副本数）
              </span>
            </div>
            <WriteOnly>
              <CdsButton disabled={busy} onClick={onOpenScale}>
                调整副本数
              </CdsButton>
            </WriteOnly>
          </div>
        </div>
      )}

      <div style={{ borderRadius: 10, padding: '14px 16px', background: 'var(--cds-surface-1)' }}>
        <div className="flex items-center justify-between gap-2 flex-wrap" style={{ marginBottom: 4 }}>
          <span style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
            水平自动伸缩 (HorizontalPodAutoscaler)
          </span>
          <div className="flex items-center gap-2">
            <Switch checked={enabled} onCheckedChange={setEnabled} aria-label="启用 HPA" />
            <span style={{ fontWeight: 600, fontSize: 12, color: enabled ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)' }}>
              {enabled ? '已启用' : '启用 HPA'}
            </span>
          </div>
        </div>
        <span className="tabular-nums" style={{ display: 'block', fontSize: 12, marginBottom: 14, color: 'var(--cds-text-secondary)' }}>
          按 CPU / 内存利用率自动扩缩副本
          {data?.exists ? ` · 当前 CPU ${data.currentCpu}%` : ' · 未配置'}
        </span>
        {hpa.loading && !hpa.data ? (
          <Loading />
        ) : enabled ? (
          <>
            <div className="flex gap-2.5 flex-wrap" style={{ marginBottom: 14 }}>
              <Field label="最小副本"><NumberInput className="tabular-nums" aria-label="最小副本" value={form.minReplicas} onChange={num('minReplicas')} /></Field>
              <Field label="最大副本"><NumberInput className="tabular-nums" aria-label="最大副本" value={form.maxReplicas} onChange={num('maxReplicas')} /></Field>
              <Field label="目标 CPU %"><NumberInput className="tabular-nums" aria-label="目标 CPU %" value={form.targetCpu} onChange={num('targetCpu')} /></Field>
              <Field label="目标内存 %（0=不启用）"><NumberInput className="tabular-nums" aria-label="目标内存 %" value={form.targetMemory} onChange={num('targetMemory')} /></Field>
            </div>
            <WriteOnly>
              <div className="flex gap-2.5">
                <CdsButton variant="primary" disabled={busy} onClick={() => onSave(form)}>保存 HPA</CdsButton>
                {data?.exists && (
                  <CdsButton
                    variant="danger"
                    disabled={busy}
                    onClick={() =>
                      confirm({
                        title: '删除 HPA',
                        description: '确认删除该水平自动伸缩策略 (HPA)？',
                        variant: 'danger',
                        confirmLabel: '删除',
                        cancelLabel: '取消',
                        onConfirm: onDelete,
                      })
                    }
                  >
                    删除 HPA
                  </CdsButton>
                )}
              </div>
            </WriteOnly>
          </>
        ) : (
          <span style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
            未启用自动伸缩。点击「启用 HPA」配置最小/最大副本与目标利用率。
          </span>
        )}
      </div>
    </div>
  )
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div style={{ flex: 1, minWidth: 0 }}>
      <span style={{ display: 'block', fontSize: 12, marginBottom: 5, color: 'var(--cds-text-secondary)' }}>{label}</span>
      {children}
    </div>
  )
}

// ============================ 版本历史 Tab ============================
export function RevisionsTab({
  name,
  namespace,
  cluster,
  tick,
  refreshToken,
  busy,
  onRollback,
}: {
  name: string
  namespace: string
  cluster: string
  tick: number
  refreshToken: number
  busy: boolean
  onRollback: (rev: number) => void
}) {
  const confirm = useCdsConfirm()
  const revs = useApi(
    () => getDeploymentRevisions(name, namespace, cluster),
    [name, namespace, cluster, tick, refreshToken],
    { resetKey: `${cluster}/${namespace}/${name}` },
  )
  const items = (revs.data?.items ?? []) as RevisionInfo[]
  const [diffRev, setDiffRev] = useState<RevisionInfo | null>(null)
  const currentRev = items.find((x) => x.current) ?? items[0]

  if (revs.loading && !revs.data) return <Loading />
  if (revs.error && !revs.data) return <ErrorState message={revs.error} />
  if (items.length === 0) return <EmptyState title="暂无版本历史" />

  // 仅序列化模板规格字段（镜像列表），避免运行态副本数与创建时间戳污染版本差异对比
  const serializeRevSpec = (r?: RevisionInfo | null) => {
    if (!r) return ''
    try {
      return yaml.dump({
        spec: {
          template: {
            spec: {
              containers: r.images.map((image, idx) => ({
                index: idx,
                image,
              })),
            },
          },
        },
      })
    } catch {
      return JSON.stringify(r.images, null, 2)
    }
  }

  return (
    <>
      <div className="flex flex-col gap-2.5">
        {items.map((r) => (
          <div key={r.name} className="flex items-center gap-3.5" style={{
              padding: '14px 16px',
              borderRadius: 8,
              background: r.current ? 'var(--cds-tint-interact)' : 'var(--cds-surface-3)',
            }}>
            <div className="flex flex-col items-center" style={{ width: 54, flex: 'none' }}>
              <span style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>修订</span>
              <Mono style={{ fontSize: 20, fontWeight: 600, color: r.current ? 'var(--cds-interact-text)' : undefined }}>
                #{r.revision}
              </Mono>
            </div>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div className="flex items-center gap-2" style={{ marginBottom: 4 }}>
                <Mono style={{ fontSize: 13, fontWeight: 600 }}>{r.name}</Mono>
                {r.current && <Badge tone="success">当前版本</Badge>}
              </div>
              {r.images.map((img, i) => (
                <Mono key={i} style={{ display: 'block', fontSize: 12, color: 'var(--cds-text-tertiary)', wordBreak: 'break-all' }}>
                  {img}
                </Mono>
              ))}
              <span className="tabular-nums" style={{ display: 'block', fontSize: 11, marginTop: 4, color: 'var(--cds-text-secondary)' }}>
                副本 {r.readyReplicas}/{r.replicas} · 创建于 {formatDateTime(r.creationTimestamp)}（{age(r.creationTimestamp)}前）
              </span>
            </div>
            <div className="flex items-center gap-2">
              {!r.current && currentRev && (
                <CdsButton size="sm" onClick={() => setDiffRev(r)}>
                  对比当前版本
                </CdsButton>
              )}
              {r.current ? (
                <Badge tone="neutral">当前版本</Badge>
              ) : (
                <WriteOnly>
                  <CdsButton
                    disabled={busy}
                    onClick={() =>
                      confirm({
                        title: `回滚到 Revision #${r.revision}`,
                        description: `确认将 ${namespace}/${name} 回滚到 revision #${r.revision}？将立即触发滚动更新。`,
                        confirmLabel: '确认回滚',
                        cancelLabel: '取消',
                        onConfirm: () => onRollback(r.revision),
                      })
                    }
                  >
                    回滚到此
                  </CdsButton>
                </WriteOnly>
              )}
            </div>
          </div>
        ))}
      </div>

      <ConfirmationDialog
        open={diffRev !== null}
        onClose={() => setDiffRev(null)}
        title={diffRev ? `版本差异对比：#${diffRev.revision} ↔ 当前 #${currentRev?.revision ?? ''}` : '版本差异对比'}
        description="下方仅对比版本间的容器镜像规格差异（运行态副本数与创建时间已剥离展示于顶部元数据栏）。"
        size="2xl"
        footer={
          diffRev ? (
            <>
              {/* 本页签不在 ReadonlyDisabled 内，取消钮无需 ignoreReadonly（避免扩大 N5 白名单）；测试断言只读下取消仍可点 */}
              <CdsButton variant="secondary" size="md" onClick={() => setDiffRev(null)}>
                取消
              </CdsButton>
              <WriteOnly>
                <CdsButton
                  variant="brand"
                  size="md"
                  onClick={() => {
                    const revNum = diffRev.revision
                    setDiffRev(null)
                    onRollback(revNum)
                  }}
                >
                  {`回滚到 #${diffRev.revision}`}
                </CdsButton>
              </WriteOnly>
            </>
          ) : undefined
        }
      >
        {diffRev && currentRev && (
          <div className="flex flex-col gap-3">
            <CdsMetaGrid
              columns={2}
              size="sm"
              items={[
                {
                  key: 'old',
                  label: `历史版本 #${diffRev.revision}`,
                  value: `${diffRev.name} · 副本 ${diffRev.readyReplicas}/${diffRev.replicas} · ${age(diffRev.creationTimestamp)}前`,
                  mono: true,
                },
                {
                  key: 'cur',
                  label: `当前版本 #${currentRev.revision}`,
                  value: `${currentRev.name} · 副本 ${currentRev.readyReplicas}/${currentRev.replicas} · ${age(currentRev.creationTimestamp)}前`,
                  mono: true,
                },
              ]}
            />
            <StreamingDiffViewer
              filename={`${name}-rev-${diffRev.revision}-vs-${currentRev.revision}.yaml`}
              language="yaml"
              oldText={serializeRevSpec(diffRev)}
              newText={serializeRevSpec(currentRev)}
              defaultViewMode="split"
              maxHeight={400}
            />
          </div>
        )}
      </ConfirmationDialog>
    </>
  )
}
