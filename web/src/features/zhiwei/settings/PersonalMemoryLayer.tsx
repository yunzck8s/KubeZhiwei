import { useEffect, useState } from 'react'
import { History, LockKeyhole, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-react'
import {
  deletePersonalMemory, listPersonalMemories, resolveMemoryConflict, restoreMemory, rollbackMemory,
  type MemoryGroup, type PersonalMemoryItem,
} from '../../../api/aiMemory'
import { ApiError } from '../../../api/client'
import { EmptyState, ErrorState, ReadonlyDisabled, SegmentedControl, WriteOnly, useCdsConfirm } from '../../../components/ui'
import { Checkbox } from '../../../components/ui/checkbox'
import { Select } from '../../../components/ui/select'
import { useDebouncedValue } from '../../../hooks/useDebouncedValue'
import { formatTime } from '../../../lib/format'
import { notify } from '../../../lib/notify'
import { useZhiweiMemoryEvents } from '../../../stores/useZhiweiMemoryEvents'
import { PersonalMemoryControlStrip } from '../PersonalMemoryControlStrip'
import { SaveAsMemoryDialog } from '../SaveAsMemoryDialog'
import { ZwBadge, ZwButton, ZwCard, ZwCardContent, ZwCardHeader, ZwCardTitle, ZwSkeleton } from '../ui/primitives'
import { MemoryHistory } from './MemoryHistory'
import { SearchBox } from './SearchBox'

const sources: Record<string, string> = {
  manual: '手动', agent_tool: '对话操作', auto_extract: '自动提炼', dream: '历史整理', hygiene: '定期整理',
}
function scopeLabel(item: PersonalMemoryItem) {
  return [item.cluster_scope || '通用', item.namespace_scope].filter(Boolean).join(' / ')
}
function memoryGroup(item: PersonalMemoryItem, now: number): MemoryGroup {
  if (item.status === 'contested' || item.conflict_note) return 'conflict'
  if (item.status === 'archived' || item.status === 'invalidated' ||
      [item.expires_at, item.valid_to].some((at) => at && Date.parse(at) <= now)) return 'inactive'
  return 'active'
}

export function PersonalMemoryLayer() {
  const confirm = useCdsConfirm()
  const [items, setItems] = useState<PersonalMemoryItem[] | null>(null)
  const [now, setNow] = useState(Date.now)
  const [group, setGroup] = useState<MemoryGroup>('active')
  const [source, setSource] = useState('')
  const [scope, setScope] = useState('')
  const [kind, setKind] = useState('')
  const [query, setQuery] = useState('')
  const [selected, setSelected] = useState<Record<string, number>>({})
  const [result, setResult] = useState('')
  const [error, setError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [editor, setEditor] = useState<PersonalMemoryItem | 'new' | null>(null)
  const [history, setHistory] = useState<PersonalMemoryItem | null>(null)
  const keyword = useDebouncedValue(query, 180).trim().toLowerCase()
  const userId = useZhiweiMemoryEvents((s) => s.userId)
  const refreshSeq = useZhiweiMemoryEvents((s) => s.refreshSeq)
  function reload() {
    setLoading(true)
    setAttempt((n) => n + 1)
  }
  useEffect(() => {
    let active = true
    listPersonalMemories({ status: 'all' }).then((res) => {
      if (!active) return
      setItems(res ?? [])
      setNow(Date.now())
      setError('')
      setLoading(false)
      setSelected({})
    }).catch((err: Error) => {
      if (!active) return
      setLoading(false)
      setError(err.message)
    })
    return () => { active = false }
  }, [attempt, refreshSeq])

  const dismiss = (item: PersonalMemoryItem) => {
    const store = useZhiweiMemoryEvents.getState()
    if (store.userId === userId) store.dismissSavedItem(item)
  }

  async function mutate(item: PersonalMemoryItem, send: () => Promise<unknown>, success: string) {
    if (busy) return
    setBusy(true)
    setResult('')
    try {
      await send()
      if (useZhiweiMemoryEvents.getState().userId !== userId) return
      dismiss(item)
      setHistory(null)
      notify.success(success, { toasterId: 'ai' })
      reload()
    } catch (err) {
      if (err instanceof ApiError && (err.status === 409 || err.status === 404)) {
        setHistory(null)
        setResult('记录已改变，请重新核对最新版本。')
        reload()
      } else setResult((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  function remove(targets: PersonalMemoryItem[]) {
    confirm({
      title: `永久删除 ${targets.length} 条个人记忆？`,
      description: '将清除对应的修订、冲突与记忆溯源。聊天原文保留。删除后无法恢复。',
      children: <ul className="m-0 pl-4 text-footnote text-ink-secondary max-h-52 overflow-y-auto">
        {targets.map((item) => <li key={item.id} className="break-words">{item.title} · {scopeLabel(item)} · v{item.revision}</li>)}
      </ul>,
      confirmLabel: '永久删除', variant: 'danger',
      onConfirm: async () => {
        setBusy(true)
        const conflicts: string[] = []
        const failed: string[] = []
        let deleted = 0
        for (const item of targets) {
          if (useZhiweiMemoryEvents.getState().userId !== userId) break
          try {
            await deletePersonalMemory(item.id, item.revision)
            deleted++
            dismiss(item)
          } catch (err) {
            if (err instanceof ApiError && err.status === 409) conflicts.push(item.title)
            else failed.push(item.title)
          }
        }
        setResult([`已删除 ${deleted} 条`, conflicts.length && `版本冲突，请重新核对 · ${conflicts.join('、')}`,
          failed.length && `删除失败，请重试 · ${failed.join('、')}`].filter(Boolean).join('。'))
        setSelected({})
        setBusy(false)
        reload()
      },
    })
  }

  const all = items ?? []
  const buckets = { active: 0, conflict: 0, inactive: 0 }
  for (const item of all) buckets[memoryGroup(item, now)]++
  const visible = all.filter((item) => memoryGroup(item, now) === group &&
    (!source || item.source_kind === source) && (!scope || scopeLabel(item) === scope) &&
    (!kind || item.kind === kind) && (!keyword || [item.title, item.content, ...(item.tags ?? []), scopeLabel(item)]
      .some((v) => v?.toLowerCase().includes(keyword))))
  const checked = visible.filter((item) => selected[item.id] === item.revision && item.revision > 0)
  const scopes = Array.from(new Set(all.map(scopeLabel))).toSorted()
  const filters = [
    { label: '来源', value: source, update: setSource, options: Object.entries(sources).map(([value, label]) => ({ value, label })) },
    { label: '范围', value: scope, update: setScope, options: scopes.map((value) => ({ value, label: value })) },
    { label: '类型', value: kind, update: setKind, options: [{ value: 'instruction', label: '指令' }, { value: 'note', label: '笔记' }] },
  ]
  return (
    <ZwCard>
      <ZwCardHeader className="flex-wrap">
        <ZwCardTitle>个人记忆</ZwCardTitle>
        <div className="flex gap-2">
          <ZwButton size="sm" disabled={loading || busy} onClick={reload}><RefreshCw size={14} aria-hidden />刷新</ZwButton>
          <WriteOnly perm="agent.chat" namespace="">
            <ZwButton variant="primary" size="sm" onClick={() => setEditor('new')}><Plus size={14} aria-hidden />新增记忆</ZwButton>
          </WriteOnly>
        </div>
      </ZwCardHeader>
      <ZwCardContent className="flex min-w-0 flex-col gap-3">
        <WriteOnly perm="agent.chat" namespace="">
          <ReadonlyDisabled perm="agent.chat" namespace="">
            <PersonalMemoryControlStrip onRunCompleted={reload} />
          </ReadonlyDisabled>
        </WriteOnly>
        <div className="flex flex-wrap items-center gap-2 justify-between">
          <SegmentedControl<MemoryGroup> size="sm" value={group} onChange={(next) => { setGroup(next); setSelected({}) }}
            options={[
              { value: 'active', label: `活跃 ${buckets.active}` },
              { value: 'conflict', label: `待核对 ${buckets.conflict}` },
              { value: 'inactive', label: `失效或归档 ${buckets.inactive}` },
            ]} />
          <WriteOnly perm="agent.chat" namespace="">
            {checked.length > 0 && <ZwButton size="xs" variant="danger" disabled={busy} onClick={() => remove(checked)}>
              删除选中项（{checked.length}）
            </ZwButton>}
          </WriteOnly>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <SearchBox width={244} placeholder="搜索标题、正文、标签或范围" value={query} onChange={setQuery} />
          {filters.map((filter) => (
            <div key={filter.label} className="min-w-0 w-[128px] max-w-full">
              <Select size="sm" aria-label={`按${filter.label}筛选`} value={filter.value || '__all__'}
                options={[{ value: '__all__', label: `全部${filter.label}` }, ...filter.options]}
                onValueChange={(v) => { filter.update(v && v !== '__all__' ? String(v) : ''); setSelected({}) }} />
            </div>
          ))}
        </div>
        {result && <div role="status" className="text-footnote text-ink-secondary break-words">{result}</div>}
        {error && <ErrorState message={error} retry={reload} />}
        {!items && loading && <ZwSkeleton className="h-24 w-full" />}
        {items && !visible.length && <EmptyState title={all.length ? '没有符合条件的记忆' : '还没有个人记忆'}
          hint={all.length ? '切换分组或调整筛选条件。' : '可以记录常用的服务别名或排查偏好。'} />}
        {visible.map((item) => {
          const conflict = group === 'conflict' && item.conflict_note
          const locked = busy || !(item.revision > 0)
          return (
            <article key={item.id} data-memory-id={item.id} className="min-w-0 flex flex-col gap-2 pt-3 border-t border-[var(--cds-border-subtle)] break-words">
              <div className="flex flex-wrap items-center gap-2">
                <WriteOnly perm="agent.chat" namespace="">
                  <Checkbox aria-label={`选择「${item.title}」`} checked={selected[item.id] === item.revision} disabled={locked || undefined}
                    onCheckedChange={(checked) => setSelected((prev) => ({ ...prev, [item.id]: checked ? item.revision : 0 }))} />
                </WriteOnly>
                <span className="min-w-0 text-body font-semibold text-ink">{item.title}</span>
                <ZwBadge>{item.kind === 'instruction' ? '常驻指令' : '笔记'}</ZwBadge>
                {item.user_edited && <ZwBadge tone="interact"><LockKeyhole size={12} aria-hidden />手动保护</ZwBadge>}
                {group === 'inactive' && <ZwBadge tone="warning">{item.status === 'archived' ? '已归档' : '已失效'}</ZwBadge>}
                <span className="tabular-nums text-caption text-ink-muted">v{item.revision}</span>
              </div>
              <div className="whitespace-pre-wrap text-body text-ink-secondary leading-relaxed">{item.content}</div>
              <div className="flex flex-wrap gap-x-3 gap-y-1 text-caption text-ink-tertiary tabular-nums">
                <span>{sources[item.source_kind ?? ''] ?? item.source_kind ?? '来源未知'}</span>
                <span>{scopeLabel(item)}</span>
                {item.entity_key && <span>关联对象 · {item.entity_key}</span>}
                <span>{item.last_verified_at ? `核验于 ${formatTime(item.last_verified_at)}` : '尚未核验'}</span>
                {item.expires_at && <span>到期 {formatTime(item.expires_at)}</span>}
                {(item.tags ?? []).map((tag) => <span key={tag}>#{tag}</span>)}
                {item.source_session_id && <a className="text-[var(--cds-interact-text)]" href={`/ai-assistant?session=${encodeURIComponent(item.source_session_id)}`} target="_blank" rel="noopener noreferrer">来源会话</a>}
              </div>
              {conflict && (
                <div className="flex flex-col gap-2 rounded-[var(--cds-radius)] bg-[var(--cds-tint-warning)] p-3 text-footnote text-ink">
                  <strong>{conflict.proposed_action === 'invalidate' ? '建议将这条记忆标记为失效' : conflict.proposed_title || '建议更正'}</strong>
                  {conflict.proposed_content && <div className="whitespace-pre-wrap">{conflict.proposed_content}</div>}
                  {!!conflict.proposed_tags?.length && <div>建议标签 · {conflict.proposed_tags.join('、')}</div>}
                  {conflict.reason && <div>{conflict.reason}</div>}
                  {conflict.evidence_summary && <div>依据 · {conflict.evidence_summary}</div>}
                  <WriteOnly perm="agent.chat" namespace="">
                    <div className="flex flex-wrap gap-2">
                      <ZwButton size="xs" variant="tinted" disabled={locked}
                        onClick={() => void mutate(item, () => resolveMemoryConflict(item.id, item.revision, 'accept_proposed'), '已采纳变更')}>
                        {conflict.proposed_action === 'invalidate' ? '确认失效' : '采用新内容'}
                      </ZwButton>
                      <ZwButton size="xs" disabled={locked}
                        onClick={() => void mutate(item, () => resolveMemoryConflict(item.id, item.revision, 'keep_mine'), '已保留当前版本')}>保留我的版本</ZwButton>
                    </div>
                  </WriteOnly>
                </div>
              )}
              <div className="flex flex-wrap gap-2">
                <ZwButton size="xs" onClick={() => setHistory(item)}><History size={14} aria-hidden />修订历史</ZwButton>
                <WriteOnly perm="agent.chat" namespace="">
                  {group === 'inactive' ? (
                    <ZwButton size="xs" variant="tinted" disabled={locked} onClick={() => confirm({
                      title: '确认内容仍然有效？', description: '恢复后，这条记忆将在 90 天内重新参与召回。请核对适用范围和内容。',
                      children: <div className="whitespace-pre-wrap break-words">{scopeLabel(item)} · {item.content}</div>,
                      confirmLabel: '确认恢复', onConfirm: () => mutate(item, () => restoreMemory(item.id, item.revision), '已恢复记忆'),
                    })}>恢复</ZwButton>
                  ) : (
                    <ZwButton size="xs" disabled={locked} onClick={() => setEditor(item)}><Pencil size={14} aria-hidden />编辑</ZwButton>
                  )}
                  <ZwButton size="xs" variant="danger" disabled={locked} onClick={() => remove([item])}><Trash2 size={14} aria-hidden />删除</ZwButton>
                </WriteOnly>
              </div>
            </article>
          )
        })}
      </ZwCardContent>
      {editor && <SaveAsMemoryDialog open item={editor === 'new' ? undefined : editor} onConflict={reload}
        onClose={() => setEditor(null)} onSaved={() => { if (editor !== 'new') dismiss(editor); setGroup('active'); reload() }} />}
      {history && <MemoryHistory id={history.id} revision={history.revision} onClose={() => setHistory(null)}
        onRollback={memoryGroup(history, now) === 'conflict' ? undefined : (target) => mutate(history, () => rollbackMemory(history.id, history.revision, target), '已恢复所选版本')} />}
    </ZwCard>
  )
}
