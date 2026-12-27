import { useEffect, useState } from 'react'
import { getAgentMemory, writeAgentClaudeMd, type PlatformPolicy } from '../../../api/aiMemory'
import { ApiError } from '../../../api/client'
import { CodeBlock, ErrorState, ReadonlyDisabled, WriteOnly, useCdsConfirm } from '../../../components/ui'
import { Textarea } from '../../../components/ui/textarea'
import { notify } from '../../../lib/notify'
import { ZwBadge, ZwButton, ZwCard, ZwCardContent, ZwCardHeader, ZwCardTitle, ZwSkeleton } from '../ui/primitives'

const limit = 8 * 1024
const bytes = (text: string) => new TextEncoder().encode(text).length

export function PlatformPolicyLayer({ canManageAdmin }: { canManageAdmin: boolean }) {
  const confirm = useCdsConfirm()
  const [current, setCurrent] = useState<PlatformPolicy | null>(null)
  const [draft, setDraft] = useState<string | null>(null)
  const [error, setError] = useState('')
  const [saving, setSaving] = useState(false)
  const [retry, setRetry] = useState(0)
  const [restore, setRestore] = useState(false)

  useEffect(() => {
    let active = true
    getAgentMemory().then((res) => {
      if (!active) return
      setCurrent(res)
      setError('')
    }).catch((err: Error) => { if (active) setError(err.message) })
    return () => { active = false }
  }, [retry])

  const saved = current?.claude_md ?? ''
  const content = restore ? current?.previous_claude_md ?? '' : draft ?? saved
  const dirty = content !== saved || restore && !!current?.degraded
  const length = bytes(content)
  const save = async () => {
    if (!current || saving || length > limit || !dirty) return
    setSaving(true)
    try {
      const flags = { expected_revision: current.revision, confirm_clear: !content.trim() || undefined }
      const res = await writeAgentClaudeMd(restore ? { ...flags, restore_previous: true } : { ...flags, content })
      if (!Number.isSafeInteger(res?.revision) || typeof res.claude_md !== 'string') throw new Error('无法确认平台规范是否保存，请重新读取')
      setCurrent(res)
      setDraft(null)
      setRestore(false)
      setError('')
      notify.success('平台规范已生效', { toasterId: 'ai' })
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        setRestore(false)
        setError('生效版本已变更。重新读取后请核对差异，再决定是否保存。')
      } else setError((err as Error).message)
    } finally {
      setSaving(false)
    }
  }
  const submit = () => {
    if (!content.trim() || restore) {
      confirm({
        title: !content.trim() ? '确认清空平台规范？' : '确认恢复上一版规范？',
        variant: !content.trim() ? 'danger' : 'default',
        description: '更改将应用于所有用户的后续回合。',
        confirmLabel: !content.trim() ? '确认清空' : '确认恢复',
        onConfirm: save,
      })
    } else void save()
  }

  return (
    <ZwCard>
      <ZwCardHeader className="flex-wrap">
        <div className="flex items-center gap-2 flex-wrap">
          <ZwCardTitle>平台运维规范</ZwCardTitle>
          {current && <ZwBadge tone="interact">生效版本 v{current.effective_revision ?? current.revision}</ZwBadge>}
          {current?.degraded && <ZwBadge tone="warning">降级运行</ZwBadge>}
          {!canManageAdmin && <ZwBadge>只读</ZwBadge>}
        </div>
        {canManageAdmin && current && (
          <WriteOnly perm={['agent.settings.manage', 'agent.skill.manage']} scopeLevel="platform">
            <div className="flex flex-wrap gap-2">
              {!!current.previous_revision && current.previous_claude_md != null && (
                <ZwButton size="sm" disabled={saving} onClick={() => setRestore((v) => !v)}>
                  {restore ? '返回编辑' : `预览上一版 v${current.previous_revision}`}
                </ZwButton>
              )}
              <ZwButton variant={dirty ? 'primary' : 'secondary'} size="sm" loading={saving}
                disabled={!!error || !dirty || length > limit || !Number.isSafeInteger(current.revision) || current.revision < 1} onClick={submit}>
                {restore ? '恢复上一版' : '保存规范'}
              </ZwButton>
            </div>
          </WriteOnly>
        )}
      </ZwCardHeader>
      <ZwCardContent className="flex flex-col gap-3">
        {error && <ErrorState message={error} retry={() => setRetry((n) => n + 1)} />}
        {current?.warning && <div role="alert" className="text-footnote text-[var(--cds-warning)]">{current.warning}</div>}
        {!current ? !error && <ZwSkeleton className="h-56 w-full" /> : (
          <>
            <div className="flex flex-wrap items-center justify-between gap-2 text-footnote text-ink-tertiary">
              <span>平台规则在每轮对话中生效。请勿写入密钥或令牌。</span>
              <span role="status" className={length > limit ? 'tabular-nums text-[var(--cds-error)]' : 'tabular-nums'}>
                {length} / {limit} 字节{length > limit ? ' · 超出上限' : ''}
              </span>
            </div>
            <div className={dirty ? 'grid gap-3 lg:grid-cols-2' : 'min-w-0'}>
              {dirty && <div className="min-w-0"><div className="text-footnote mb-2 text-ink-tertiary">当前生效</div>
                <CodeBlock code={saved || '未配置'} language="markdown" maxHeight={400} /></div>}
              <div className="min-w-0">
                {dirty && <div className="text-footnote mb-2 text-ink-tertiary">{restore ? '待恢复版本' : '待保存内容'}</div>}
                {canManageAdmin && !restore ? (
                  <ReadonlyDisabled perm={['agent.settings.manage', 'agent.skill.manage']} scopeLevel="platform">
                    <Textarea aria-label="平台运维规范（CLAUDE.md）" value={content} rows={14} disabled={saving || undefined}
                      className="font-mono" onChange={(event) => setDraft(event.target.value)} aria-invalid={length > limit || undefined} />
                  </ReadonlyDisabled>
                ) : <CodeBlock code={content || '未配置'} language="markdown" filename="CLAUDE.md" maxHeight={400} />}
              </div>
            </div>
          </>
        )}
      </ZwCardContent>
    </ZwCard>
  )
}
