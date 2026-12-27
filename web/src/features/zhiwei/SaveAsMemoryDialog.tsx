// 沉淀为个人记忆弹窗（SaveAsMemoryDialog）· CDS 4.0
import { useRef, useState } from 'react'
import { createPersonalMemory, updatePersonalMemory } from '../../api/ai'
import { ApiError } from '../../api/client'
import type { PersonalMemoryItem, PersonalMemoryKind } from '../../api/ai'
import { ConfirmationDialog, ReadonlyDisabled, SegmentedControl, WriteOnly } from '../../components/ui'
import { Combobox } from '../../components/ui/combobox'
import { Input } from '../../components/ui/input'
import { Textarea } from '../../components/ui/textarea'
import { notify } from '../../lib/notify'

const SUGGESTED_TAGS = ['preference', 'fact', 'environment', 'note', 'cluster']

function deriveDefaultTitle(text: string): string {
  const firstLine = text
    .split('\n')
    .map((line) => line.replace(/^[#>*\-\d.\s]+/, '').trim())
    .find(Boolean)
  if (!firstLine) return ''
  return firstLine.length > 48 ? `${firstLine.slice(0, 48)}…` : firstLine
}

function deriveDefaultExcerpt(text: string): string {
  const trimmed = text.trim()
  return trimmed.length > 800 ? `${trimmed.slice(0, 800)}…` : trimmed
}

export interface SaveAsMemoryDialogProps {
  open: boolean
  text?: string
  item?: PersonalMemoryItem
  initialCluster?: string
  onConflict?: () => void
  onClose: () => void
  onSaved?: () => void
}

export function SaveAsMemoryDialog({ open, text = '', item, initialCluster = '', onClose, onSaved, onConflict }: SaveAsMemoryDialogProps) {
  const [kind, setKind] = useState<PersonalMemoryKind>(item?.kind ?? 'note')
  const [title, setTitle] = useState(() => item?.title ?? deriveDefaultTitle(text))
  const [content, setContent] = useState(() => item?.content ?? deriveDefaultExcerpt(text))
  const [tags, setTags] = useState<string[]>(item?.tags ?? [])
  const [entityKey, setEntityKey] = useState(item?.entity_key ?? '')
  const [cluster, setCluster] = useState(item?.cluster_scope ?? initialCluster)
  const [namespace, setNamespace] = useState(item?.namespace_scope ?? '')
  const [error, setError] = useState('')
  const [saving, setSaving] = useState(false)
  const [fieldErrors, setFieldErrors] = useState<{ title?: string; content?: string }>({})
  const pendingWrite = useRef<{ payload: string; id: string } | null>(null)
  const titleRef = useRef<HTMLInputElement | null>(null)
  const contentRef = useRef<HTMLTextAreaElement | null>(null)

  const handleConfirm = async () => {
    const cleanTitle = title.trim()
    const cleanContent = content.trim()
    const nextErrors: { title?: string; content?: string } = {}
    if (!cleanTitle) nextErrors.title = '请填写记忆标题'
    if (!cleanContent) nextErrors.content = '请填写记忆内容'
    if (nextErrors.title || nextErrors.content) {
      setFieldErrors(nextErrors)
      if (nextErrors.title) titleRef.current?.focus()
      else if (nextErrors.content) contentRef.current?.focus()
      return
    }
    if (namespace.trim() && !cluster.trim()) { setError('指定命名空间时请填写所属集群'); return }
    setError('')
    setFieldErrors({})
    setSaving(true)
    try {
      const draft = {
        kind,
        title: cleanTitle,
        content: cleanContent,
        tags,
        cluster_scope: cluster.trim(),
        namespace_scope: namespace.trim(),
        entity_key: entityKey.trim(),
      }
      // 仅在重试同一份表单时复用操作 ID。内容改变后视为一次新的写入。
      const payload = JSON.stringify(draft)
      if (pendingWrite.current?.payload !== payload) {
        pendingWrite.current = { payload, id: `manual-${crypto.getRandomValues(new Uint32Array(4)).join('-')}` }
      }
      const body = { ...draft, operation_id: pendingWrite.current.id }
      if (item) await updatePersonalMemory(item.id, { ...body, expected_revision: item.revision })
      else await createPersonalMemory(body)
      notify.success(item ? '已更新个人记忆' : '已保存到个人记忆库', { toasterId: 'ai', description: cleanTitle })
      onSaved?.()
      onClose()
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        setError('记忆已变更，请复制所需内容后关闭，核对最新版本再编辑。')
        onConflict?.()
      } else setError((e as Error).message || '保存个人记忆失败')
    } finally {
      setSaving(false)
    }
  }

  const dialog = (
    <ConfirmationDialog
      open={open}
      size="md"
      title={item ? `编辑个人记忆 · v${item.revision}` : text ? '沉淀为个人记忆' : '新增个人记忆'}
      description="仅自己可见。请核对内容与适用范围，勿保存密钥或凭据。保存后受手动保护。"
      confirmLabel="保存"
      cancelLabel="取消"
      confirmLoading={saving}
      onClose={onClose}
      onConfirm={() => void handleConfirm()}
    >
      <div className="flex flex-col gap-3 pt-1">
        {error && <div role="alert" className="text-footnote text-[var(--cds-error)]">{error}</div>}
        <div>
          <div className="text-caption text-ink-tertiary mb-1">记忆类型</div>
          <SegmentedControl<PersonalMemoryKind>
            size="sm"
            value={kind}
            onChange={setKind}
            options={[
              { value: 'note', label: '环境事实 / 备忘' },
              { value: 'instruction', label: '个人指令 / 偏好' },
            ]}
          />
        </div>
        <div>
          <div className="text-caption text-ink-tertiary mb-1">标题</div>
          <Input
            ref={titleRef}
            aria-label="记忆标题"
            aria-invalid={fieldErrors.title ? true : undefined}
            value={title}
            placeholder="例如：生产 ingress 超时优先核查 upstream"
            onValueChange={(v) => {
              setTitle(v)
              if (fieldErrors.title) setFieldErrors((prev) => ({ ...prev, title: undefined }))
            }}
          />
          {fieldErrors.title && (
            <div role="alert" className="text-caption text-[var(--cds-error)] mt-1">
              {fieldErrors.title}
            </div>
          )}
        </div>
        <div className="grid gap-2 sm:grid-cols-2">
          <label className="text-caption text-ink-tertiary">适用集群
            <Input aria-label="适用集群" value={cluster} placeholder="留空表示通用" onValueChange={setCluster} />
          </label>
          <label className="text-caption text-ink-tertiary">命名空间
            <Input aria-label="命名空间" value={namespace} placeholder="留空表示不限" onValueChange={setNamespace} />
          </label>
        </div>
        <label className="text-caption text-ink-tertiary">
          关联对象（可选）
          <Input aria-label="关联对象" maxLength={160} value={entityKey} onValueChange={setEntityKey}
            placeholder="例如 gateway.timeout，供同一范围内的后续核对使用" />
        </label>
        <div>
          <div className="text-caption text-ink-tertiary mb-1">标签</div>
          <Combobox
            multiple
            allowCreate
            aria-label="记忆标签"
            value={tags}
            options={SUGGESTED_TAGS.map((t) => ({ value: t, label: t }))}
            placeholder="输入或选择标签"
            onValueChange={(next) => setTags(next.map(String))}
          />
        </div>
        <div>
          <div className="text-caption text-ink-tertiary mb-1">内容摘要</div>
          <Textarea
            ref={contentRef}
            aria-label="记忆内容"
            aria-invalid={fieldErrors.content ? true : undefined}
            rows={5}
            value={content}
            placeholder="提炼需要长期记住的事实或偏好"
            onChange={(e) => {
              setContent(e.target.value)
              if (fieldErrors.content) setFieldErrors((prev) => ({ ...prev, content: undefined }))
            }}
          />
          {fieldErrors.content && (
            <div role="alert" className="text-caption text-[var(--cds-error)] mt-1">
              {fieldErrors.content}
            </div>
          )}
        </div>
      </div>
    </ConfirmationDialog>
  )

  return (
    <WriteOnly perm="agent.chat" namespace="">
      <ReadonlyDisabled perm="agent.chat" namespace="">{dialog}</ReadonlyDisabled>
    </WriteOnly>
  )
}
