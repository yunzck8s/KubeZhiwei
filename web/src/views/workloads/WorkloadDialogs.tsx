// 工作负载列表页的三个确认弹窗：删除确认、扩缩容、改镜像（来自原 Workloads.tsx 的 DeleteConfirm / ScaleModal / ImageModal，已改用 shadcn）。
// ScaleModal / ImageModal 同时被 WorkloadDetail.tsx 引用（经 Workloads.tsx 再导出），导出名与 props 冻结。
import { useState } from 'react'
import { ConfirmationDialog, Mono } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Input } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'

/** 删除确认弹窗：展示资源名 / 命名空间与级联影响说明 */
export function DeleteConfirm({
  name,
  namespace,
  kindLabel,
  impact,
  busy,
  onCancel,
  onConfirm,
}: {
  name: string
  namespace: string
  kindLabel: string
  impact?: string
  busy: boolean
  onCancel: () => void
  onConfirm: () => void
}) {
  return (
    <ConfirmationDialog
      open
      title={`删除 ${kindLabel}`}
      confirmLabel="删除"
      cancelLabel="取消"
      variant="danger"
      confirmLoading={busy}
      onClose={onCancel}
      onConfirm={onConfirm}
      size="sm"
    >
      <div className="flex items-center gap-2 rounded-cds bg-[var(--cds-surface-3)] px-[13px] py-[9px]">
        <span className="min-w-0 flex-1 font-semibold">
          <Mono style={{ fontSize: 12, wordBreak: 'break-all' }}>{name}</Mono>
        </span>
        <span className="flex-none text-[var(--cds-text-secondary)]">
          <Mono style={{ fontSize: 11 }}>{namespace}</Mono>
        </span>
      </div>
      {impact && <Alert tone="warning" showIcon title={impact} className="mt-2.5" />}
    </ConfirmationDialog>
  )
}

/** 扩缩容弹窗：显示当前副本数，输入目标副本数（允许 0） */
export function ScaleModal({
  name,
  namespace,
  current,
  busy,
  onCancel,
  onConfirm,
}: {
  name: string
  namespace: string
  current: number
  busy: boolean
  onCancel: () => void
  onConfirm: (num: number) => void
}) {
  const [num, setNum] = useState(current)
  const valid = Number.isInteger(num) && num >= 0
  return (
    <ConfirmationDialog
      open
      title="扩缩容"
      confirmLabel="确认"
      cancelLabel="取消"
      confirmDisabled={!valid}
      confirmLoading={busy}
      onClose={onCancel}
      onConfirm={() => onConfirm(num)}
      size="sm"
    >
      <Mono style={{ display: 'block', fontWeight: 600, marginBottom: 12, wordBreak: 'break-all' }}>
        {namespace}/{name}
      </Mono>
      <div className="mb-3 text-footnote font-semibold text-[var(--cds-text-tertiary)]">
        当前副本数 <Mono style={{ color: 'var(--cds-text-primary)', fontWeight: 600 }}>{current}</Mono>
      </div>
      <label htmlFor="workload-scale-target" className="mb-1.5 block text-footnote font-semibold">
        目标副本数
      </label>
      <NumberInput id="workload-scale-target" min={0} step={1} value={num} onChange={(v) => setNum(v ?? 0)} className="w-full [&_input]:font-mono" />
    </ConfirmationDialog>
  )
}

/** 改镜像弹窗：后端仅替换镜像 tag（保留仓库与镜像名），故输入框只接受 tag，禁止完整镜像（含 : 或 /） */
export function ImageModal({
  name,
  namespace,
  currentImage,
  busy,
  onCancel,
  onConfirm,
}: {
  name: string
  namespace: string
  currentImage: string
  busy: boolean
  onCancel: () => void
  onConfirm: (tag: string) => void
}) {
  const [tag, setTag] = useState('')
  const trimmed = tag.trim()
  const valid = trimmed !== '' && !/[:/\s]/.test(trimmed)
  const invalid = tag !== '' && !valid
  return (
    <ConfirmationDialog
      open
      title="修改镜像"
      confirmLabel="确认"
      cancelLabel="取消"
      confirmDisabled={!valid}
      confirmLoading={busy}
      onClose={onCancel}
      onConfirm={() => onConfirm(trimmed)}
      size="sm"
    >
      <Mono style={{ display: 'block', fontWeight: 600, marginBottom: 12, wordBreak: 'break-all' }}>
        {namespace}/{name}
      </Mono>
      <div className="mb-1.5 text-footnote font-semibold">当前镜像</div>
      <Mono
        style={{
          display: 'block',
          fontSize: 12,
          fontWeight: 600,
          color: 'var(--cds-text-secondary)',
          background: 'var(--cds-surface-3)',
          borderRadius: 6,
          padding: '7px 10px',
          wordBreak: 'break-all',
          marginBottom: 12,
        }}
      >
        {currentImage}
      </Mono>
      <label htmlFor="workload-image-tag" className="mb-1.5 block text-footnote font-semibold">
        新镜像 tag（仅 tag，镜像名保持不变）
      </label>
      <Input
        id="workload-image-tag"
        value={tag}
        onChange={(e) => setTag(e.target.value)}
        placeholder="如 v1.2.3"
        status={invalid ? 'error' : undefined}
        aria-invalid={invalid || undefined}
        aria-describedby={invalid ? 'workload-image-tag-error' : undefined}
        className="font-mono"
      />
      {invalid && (
        <div id="workload-image-tag-error" className="mt-1.5 text-footnote font-semibold text-[var(--cds-error)]">
          仅填写镜像 tag（如 v1.2.3），不要包含镜像名或冒号
        </div>
      )}
    </ConfirmationDialog>
  )
}
