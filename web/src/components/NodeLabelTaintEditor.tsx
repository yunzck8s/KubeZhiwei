import { useState } from 'react'
import { ChevronDown, Lock, Plus, X } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { updateNodeLabels, updateNodeTaints } from '../api/k8s'
import type { NodeDetail, Pod } from '../api/types'
import {
  isRoleLabelKey,
  LABEL_PRESETS,
  previewNoExecuteEvictions,
  splitNodeLabels,
  splitNodeTaints,
  TAINT_PRESETS,
  validateLabelKey,
  validateLabelRows,
  validateLabelValue,
  validateTaintKey,
  validateTaintRows,
} from '../lib/node'
import { CdsButton, ConfirmationDialog, Mono, cdsConfirm } from './ui'
import { Alert } from './ui/alert'
import { Badge } from './ui/badge'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from './ui/collapsible'
import { Input } from './ui/input'
import { useReadonly } from './ui/readonly-context'
import { Select } from './ui/select'
import { useMessage } from './ui/use-message'

// 输入框的 font-mono 类会被 global.css 里不在 layer 内的 input { font-family: inherit } 盖掉，所以输入框用内联 fontFamily
const MONO = "'JetBrains Mono', monospace"

const EFFECT_OPTIONS = [
  { value: 'NoSchedule', label: 'NoSchedule — 禁止新 Pod 调度（现有 Pod 不受影响）' },
  { value: 'PreferNoSchedule', label: 'PreferNoSchedule — 尽量不调度新 Pod（软限制）' },
  { value: 'NoExecute', label: 'NoExecute — 禁止调度并立即驱逐现有无容忍 Pod' },
]

/** 标签编辑器：预设芯片 + 可编辑行（角色与自定义标签）+ 行内校验 + 系统内置只读标签折叠区 */
export function LabelEditorSection({
  node,
  rows,
  onChange,
}: {
  node: NodeDetail
  rows: { k: string; v: string }[]
  onChange: (rows: { k: string; v: string }[]) => void
}) {
  const { system } = splitNodeLabels(node.metadata?.labels)
  // 预设芯片是写入口：只读上下文（ReadonlyDisabled）里不可点（Badge 本身不读 ReadonlyContext）
  const readonly = useReadonly()
  const [sysOpen, setSysOpen] = useState(false)

  const keyCounts: Record<string, number> = {}
  for (const r of rows) {
    const k = r.k.trim()
    if (k) keyCounts[k] = (keyCounts[k] ?? 0) + 1
  }

  return (
    <div className="flex flex-col gap-3">
      {/* 快捷预设 */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
        <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginRight: 2 }}>快捷预设：</span>
        {LABEL_PRESETS.map((p) => {
          const exists = rows.some((r) => r.k.trim() === p.k)
          const clickable = !exists && !readonly
          return (
            <Badge
              key={p.k}
              tone={exists ? 'neutral' : p.k.startsWith('node-role.kubernetes.io/') ? 'neutral' : 'info'}
              className={exists ? 'opacity-55' : undefined}
              style={{ userSelect: 'none' }}
              onClick={clickable ? () => onChange([...rows, { k: p.k, v: p.v }]) : undefined}
            >
              + {p.label}
              {exists ? ' (已添加)' : ''}
            </Badge>
          )
        })}
      </div>

      {/* 可编辑标签行 */}
      <div className="flex flex-col gap-2">
        {rows.length === 0 && (
          <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', padding: '6px 0' }}>
            暂无自定义或角色标签，可点击上方快捷预设或下方「添加标签」按钮新增。
          </div>
        )}
        {rows.map((r, i) => {
          const trimmedK = r.k.trim()
          const trimmedV = r.v.trim()
          const nonEmpty = trimmedK !== '' || trimmedV !== ''
          const keyErr = nonEmpty ? validateLabelKey(trimmedK) : null
          const valErr = nonEmpty && !keyErr ? validateLabelValue(trimmedV) : null
          const dupErr = nonEmpty && !keyErr && trimmedK && (keyCounts[trimmedK] ?? 0) > 1 ? `存在重复的标签键 "${trimmedK}"` : null
          const rowErr = keyErr ?? valErr ?? dupErr
          const isRole = isRoleLabelKey(trimmedK)

          return (
            <div key={i}>
              <div className="flex items-center gap-[7px]">
                <Input
                  value={r.k}
                  status={keyErr || dupErr ? 'error' : undefined}
                  aria-label={`标签键 ${i + 1}`}
                  placeholder="key（例如 env 或 node-role.kubernetes.io/worker）"
                  className="min-w-0 flex-[1.45] font-mono"
                  style={{ fontFamily: MONO }}
                  suffix={isRole ? <Badge size="sm" tone="neutral">角色</Badge> : undefined}
                  onChange={(e) => onChange(rows.map((x, j) => (j === i ? { ...x, k: e.target.value } : x)))}
                />
                <span style={{ color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>=</span>
                <Input
                  value={r.v}
                  status={valErr ? 'error' : undefined}
                  aria-label={`标签值 ${i + 1}`}
                  placeholder={isRole ? '角色值通常留空' : 'value'}
                  className="min-w-0 flex-1 font-mono"
                  style={{ fontFamily: MONO }}
                  onChange={(e) => onChange(rows.map((x, j) => (j === i ? { ...x, v: e.target.value } : x)))}
                />
                <CdsButton
                  aria-label={`移除第 ${i + 1} 行标签`}
                  variant="ghost"
                  size="icon"
                  icon={<X size="1em" />}
                  onClick={() => onChange(rows.filter((_, j) => j !== i))}
                />
              </div>
              {rowErr && (
                <div style={{ fontSize: 12, color: 'var(--cds-error)', marginTop: 3, paddingLeft: 2 }}>
                  {rowErr}
                </div>
              )}
            </div>
          )
        })}
        <CdsButton variant="outline" className="w-full" icon={<Plus size="1em" />} onClick={() => onChange([...rows, { k: '', v: '' }])}>
          添加标签
        </CdsButton>
      </div>

      {/* 系统内置标签只读折叠面板（读操作，不随只读上下文锁定） */}
      {system.length > 0 && (
        <Collapsible open={sysOpen} onOpenChange={setSysOpen} className="rounded-cds bg-[var(--cds-surface-2)]">
          <CollapsibleTrigger
            className="flex w-full items-center justify-between gap-2 px-3 py-2 text-left outline-none"
            style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 600 }}
          >
            <span className="inline-flex items-center gap-1.5">
              <Lock size="1em" />
              系统内置标签（只读，共 {system.length} 项，保存时自动保留）
            </span>
            <ChevronDown size="1em" className={sysOpen ? 'rotate-180' : undefined} aria-hidden="true" />
          </CollapsibleTrigger>
          <CollapsibleContent>
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, padding: '4px 12px 12px' }}>
              {system.map(({ k, v }) => (
                <Badge key={k} className="whitespace-normal break-all text-left" style={{ fontFamily: MONO, height: 'auto', minHeight: 24 }}>
                  {k}
                  {v ? `=${v}` : ''}
                </Badge>
              ))}
            </div>
          </CollapsibleContent>
        </Collapsible>
      )}
    </div>
  )
}

/** 污点编辑器：隔离影响提示 + 预设芯片 + 可编辑污点行 + 系统/退役受保护污点只读锁定区 */
export function TaintEditorSection({
  node,
  rows,
  onChange,
}: {
  node: NodeDetail
  rows: { key: string; value: string; effect: string }[]
  onChange: (rows: { key: string; value: string; effect: string }[]) => void
}) {
  const { protectedTaints } = splitNodeTaints(node.spec?.taints)
  const hadNoTaints = (node.spec?.taints ?? []).length === 0
  const hasNewTaint = rows.some((r) => r.key.trim() !== '')
  const readonly = useReadonly()

  const uniqCounts: Record<string, number> = {}
  for (const r of rows) {
    const k = r.key.trim()
    if (k) {
      const u = `${k}:${r.effect}`
      uniqCounts[u] = (uniqCounts[u] ?? 0) + 1
    }
  }

  return (
    <div className="flex flex-col gap-3">
      {hadNoTaints && hasNewTaint && (
        <Alert
          tone="info"
          showIcon
          title="添加污点后节点状态将标记为「已隔离」，且不再出现在工作负载默认节点亲和调度候选列表中。"
        />
      )}

      {/* 快捷预设 */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
        <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginRight: 2 }}>快捷预设：</span>
        {TAINT_PRESETS.map((p) => {
          const exists = rows.some((r) => r.key.trim() === p.key && r.effect === p.effect)
          const clickable = !exists && !readonly
          return (
            <Badge
              key={`${p.key}:${p.effect}`}
              tone={exists ? 'neutral' : p.effect === 'NoExecute' ? 'error' : 'warning'}
              className={exists ? 'opacity-55' : undefined}
              style={{ userSelect: 'none' }}
              onClick={clickable ? () => onChange([...rows, { key: p.key, value: p.value, effect: p.effect }]) : undefined}
            >
              + {p.label}
              {exists ? ' (已添加)' : ''}
            </Badge>
          )
        })}
      </div>

      {/* 可编辑污点行 */}
      <div className="flex flex-col gap-2.5">
        {rows.length === 0 && (
          <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', padding: '6px 0' }}>
            暂无自定义污点，可点击上方快捷预设或下方「添加污点」按钮新增。
          </div>
        )}
        {rows.map((t, i) => {
          const trimmedK = t.key.trim()
          const trimmedV = t.value.trim()
          const nonEmpty = trimmedK !== '' || trimmedV !== ''
          const keyErr = nonEmpty ? validateTaintKey(trimmedK) : null
          const valErr = nonEmpty && !keyErr ? validateLabelValue(trimmedV) : null
          const uniq = `${trimmedK}:${t.effect}`
          const dupErr =
            nonEmpty && !keyErr && trimmedK && (uniqCounts[uniq] ?? 0) > 1
              ? `存在重复的污点键与效果组合 "${uniq}"`
              : null
          const rowErr = keyErr ?? valErr ?? dupErr

          return (
            <div
              key={i}
              style={{
                background: rowErr || t.effect === 'NoExecute' ? 'var(--cds-tint-error)' : 'var(--cds-surface-1)',
                borderRadius: 8,
                padding: '11px 12px',
              }}
            >
              <div style={{ display: 'flex', alignItems: 'center', gap: 7, marginBottom: 8 }}>
                <Input
                  value={t.key}
                  status={keyErr || dupErr ? 'error' : undefined}
                  aria-label={`污点键 ${i + 1}`}
                  onChange={(e) => onChange(rows.map((x, j) => (j === i ? { ...x, key: e.target.value } : x)))}
                  placeholder="key（例如 dedicated）"
                  className="min-w-0 flex-[1.4] font-mono"
                  style={{ fontFamily: MONO }}
                />
                <span style={{ color: 'var(--cds-text-tertiary)', fontWeight: 600 }}>=</span>
                <Input
                  value={t.value}
                  status={valErr ? 'error' : undefined}
                  aria-label={`污点值 ${i + 1}`}
                  onChange={(e) => onChange(rows.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))}
                  placeholder="value（可留空）"
                  className="min-w-0 flex-1 font-mono"
                  style={{ fontFamily: MONO }}
                />
                <CdsButton
                  aria-label={`移除第 ${i + 1} 行污点`}
                  variant="ghost"
                  size="icon"
                  icon={<X size="1em" />}
                  onClick={() => onChange(rows.filter((_, j) => j !== i))}
                />
              </div>
              <Select
                aria-label={`污点效果 ${i + 1}`}
                value={t.effect}
                onValueChange={(v) => {
                  if (v) onChange(rows.map((x, j) => (j === i ? { ...x, effect: v } : x)))
                }}
                options={EFFECT_OPTIONS}
              />
              {rowErr && (
                <div style={{ fontSize: 12, color: 'var(--cds-error)', marginTop: 6 }}>
                  {rowErr}
                </div>
              )}
            </div>
          )
        })}
        <CdsButton
          variant="outline"
          className="w-full"
          icon={<Plus size="1em" />}
          onClick={() => onChange([...rows, { key: '', value: '', effect: 'NoSchedule' }])}
        >
          添加污点
        </CdsButton>
      </div>

      {/* 受保护污点只读区 */}
      {protectedTaints.length > 0 && (
        <div
          style={{
            borderRadius: 8,
            padding: '10px 12px',
            background: 'var(--cds-surface-1)',
          }}
        >
          <div className="inline-flex items-center gap-1.5" style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 8 }}>
            <Lock size="1em" />
            系统 / 退役受保护污点（只读，保存时自动保留）
          </div>
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
            {protectedTaints.map((pt, idx) => (
              <Badge key={idx} tone="warning" style={{ fontFamily: MONO }}>
                {pt.key}
                {pt.value ? `=${pt.value}` : ''}:{pt.effect}
                {pt.key === 'kubea.io/retired' ? '（由「节点退役」流程管理）' : ''}
              </Badge>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

/** 保存污点前的校验与 NoExecute 驱逐影响二次确认 */
// eslint-disable-next-line react-refresh/only-export-components
export async function confirmSaveNodeTaints(opts: {
  node: NodeDetail
  nextRows: { key: string; value: string; effect: string }[]
  nodePods: Pod[]
  onConfirm: () => Promise<void>
}): Promise<void> {
  const err = validateTaintRows(opts.nextRows)
  if (err) {
    throw new Error(err)
  }

  const cleanRows = opts.nextRows
    .map((r) => ({ key: r.key.trim(), value: r.value.trim(), effect: r.effect.trim() }))
    .filter((r) => r.key !== '')

  const { addedNoExecute, affectedPods } = previewNoExecuteEvictions(
    opts.nodePods,
    opts.node.spec?.taints,
    cleanRows,
  )

  if (addedNoExecute.length === 0) {
    await opts.onConfirm()
    return
  }

  await new Promise<void>((resolve, reject) => {
    cdsConfirm({
      title: '确认应用 NoExecute 污点？',
      confirmLabel: '确认应用',
      cancelLabel: '取消',
      variant: 'danger',
      size: 'md',
      children: (
        <div style={{ fontSize: 13, marginTop: 8 }}>
          <div style={{ marginBottom: 8 }}>
            即将新增或变更以下 <Badge tone="error">NoExecute</Badge> 污点：
          </div>
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, marginBottom: 12 }}>
            {addedNoExecute.map((t, i) => (
              <Badge key={i} tone="error" style={{ fontFamily: MONO }}>
                {t.key}
                {t.value ? `=${t.value}` : ''}:{t.effect}
              </Badge>
            ))}
          </div>
          {affectedPods.length > 0 ? (
            <Alert
              tone="error"
              showIcon
              title={
                <span>
                  当前节点上共有 <b>{affectedPods.length}</b> 个业务 Pod 缺少对应容忍（Toleration），保存后将被 Kubernetes <b>立即驱逐</b>：
                </span>
              }
              description={
                <div style={{ marginTop: 6, maxHeight: 160, overflowY: 'auto' }}>
                  {affectedPods.slice(0, 8).map((p) => {
                    const ns = p.metadata?.namespace ?? 'default'
                    const n = p.metadata?.name ?? ''
                    return (
                      <div key={`${ns}/${n}`} style={{ fontFamily: MONO, fontSize: 12, lineHeight: '20px' }}>
                        • {ns}/{n}
                      </div>
                    )
                  })}
                  {affectedPods.length > 8 && (
                    <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 4 }}>
                      …等共 {affectedPods.length} 个 Pod
                    </div>
                  )}
                </div>
              }
            />
          ) : (
            <Alert
              tone="warning"
              showIcon
              title="当前节点上的现有 Pod 均已具备容忍或属于 DaemonSet，暂无 Pod 会被立即驱逐，但后续无容忍 Pod 将无法运行。"
            />
          )}
        </div>
      ),
      onConfirm: async () => {
        try {
          await opts.onConfirm()
          resolve()
        } catch (e) {
          reject(e)
        }
      },
      onCancel: () => resolve(),
    })
  })
}

/** 节点列表行操作：编辑标签弹窗 */
export function NodeLabelsModal({ node, onClose }: { node: NodeDetail; onClose: () => void }) {
  const { cluster, refresh } = useApp()
  const message = useMessage()
  const name = node.metadata?.name ?? ''
  const [rows, setRows] = useState(() => splitNodeLabels(node.metadata?.labels).editable)
  const [saving, setSaving] = useState(false)

  async function save() {
    const err = validateLabelRows(rows)
    if (err) {
      message.error(err)
      return
    }
    const { system } = splitNodeLabels(node.metadata?.labels)
    const labels: Record<string, string> = {}
    for (const s of system) labels[s.k] = s.v
    for (const r of rows) {
      const k = r.k.trim()
      if (k) labels[k] = r.v.trim()
    }
    setSaving(true)
    try {
      await updateNodeLabels(name, labels, cluster)
      message.success('节点标签已更新')
      refresh()
      onClose()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  return (
    <ConfirmationDialog
      open
      title={
        <div className="flex items-center gap-[9px]">
          编辑节点标签
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{name}</Mono>
        </div>
      }
      size="lg"
      confirmLabel="保存标签"
      cancelLabel="取消"
      confirmLoading={saving}
      onClose={onClose}
      onConfirm={() => void save()}
    >
      <LabelEditorSection node={node} rows={rows} onChange={setRows} />
    </ConfirmationDialog>
  )
}

/** 节点列表行操作：设置污点弹窗 */
export function NodeTaintsModal({
  node,
  nodePods,
  onClose,
}: {
  node: NodeDetail
  nodePods: Pod[]
  onClose: () => void
}) {
  const { cluster, refresh } = useApp()
  const message = useMessage()
  const name = node.metadata?.name ?? ''
  const [rows, setRows] = useState(() => splitNodeTaints(node.spec?.taints).editable)
  const [saving, setSaving] = useState(false)

  async function save() {
    try {
      await confirmSaveNodeTaints({
        node,
        nextRows: rows,
        nodePods,
        onConfirm: async () => {
          const { protectedTaints } = splitNodeTaints(node.spec?.taints)
          const merged = [
            ...protectedTaints,
            ...rows
              .map((r) => ({ key: r.key.trim(), value: r.value.trim(), effect: r.effect.trim() }))
              .filter((r) => r.key !== ''),
          ]
          setSaving(true)
          try {
            await updateNodeTaints(name, merged, cluster)
            message.success('节点污点已更新')
            refresh()
            onClose()
          } finally {
            setSaving(false)
          }
        },
      })
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  return (
    <ConfirmationDialog
      open
      title={
        <div className="flex items-center gap-[9px]">
          设置节点污点
          <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{name}</Mono>
        </div>
      }
      size="lg"
      confirmLabel="保存污点"
      cancelLabel="取消"
      confirmLoading={saving}
      onClose={onClose}
      onConfirm={() => void save()}
    >
      <TaintEditorSection node={node} rows={rows} onChange={setRows} />
    </ConfirmationDialog>
  )
}
