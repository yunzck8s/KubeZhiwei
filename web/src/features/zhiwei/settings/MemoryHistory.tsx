import { useEffect, useState } from 'react'
import { listMemoryRevisions, type MemoryRevision, type PersonalMemoryItem } from '../../../api/aiMemory'
import { ErrorState, WriteOnly, useCdsConfirm } from '../../../components/ui'
import { DialogModal } from '../../../components/ui/dialog'
import { formatTime } from '../../../lib/format'
import { ZwButton, ZwSkeleton } from '../ui/primitives'

const operations: Record<string, string> = {
  create: '创建', correct: '纠正', extend: '补充', invalidate: '标记失效', restore: '恢复',
  user_edit: '手动编辑', conflict_mark: '提出冲突', conflict_resolve: '裁决冲突', rollback: '回滚',
  hygiene_merge: '合并', hygiene_archive: '归档', contested: '待核对', undo: '撤销', baseline: '原始版本',
}

function Snapshot({ label, item }: { label: string; item?: PersonalMemoryItem }) {
  return (
    <div className="min-w-0 rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] p-3 break-words">
      <div className="text-caption text-ink-tertiary">{label}</div>
      {item ? <>
        <div className="mt-1 text-footnote font-semibold text-ink">{item.title}</div>
        <div className="mb-1 text-caption text-ink-tertiary">
          {[item.kind === 'instruction' ? '指令' : '笔记', item.cluster_scope || '通用', item.namespace_scope, ...(item.tags ?? [])].filter(Boolean).join(' · ')}
        </div>
        <div className="text-footnote text-ink-secondary whitespace-pre-wrap">{item.content}</div>
      </> : <span className="text-footnote text-ink-muted">无记录</span>}
    </div>
  )
}

export function MemoryHistory({ id, revision, onRollback, onClose }: {
  id: string
  revision: number
  onRollback?: (target: number) => Promise<void>
  onClose: () => void
}) {
  const confirm = useCdsConfirm()
  const [rows, setRows] = useState<MemoryRevision[]>([])
  const [cursor, setCursor] = useState<number>()
  const [more, setMore] = useState(false)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    let active = true
    listMemoryRevisions(id, cursor).then((page) => {
      if (!active) return
      const next = (page ?? []).filter((row) => cursor == null || row.revision < cursor)
      setRows((prev) => cursor == null ? next : [...prev, ...next])
      setMore(next.length === 50)
      setError('')
      setLoading(false)
    }).catch((err: Error) => {
      if (!active) return
      setError(err.message)
      setLoading(false)
    })
    return () => { active = false }
  }, [attempt, cursor, id])

  return (
    <DialogModal open width={740} title="修订历史" description={`查看版本 v${revision} 及变更依据`} footer={null} onCancel={onClose}>
      <div className="flex flex-col gap-3">
        {rows.map((row) => (
          <section key={row.revision} className="flex flex-col gap-2">
            <div className="flex flex-wrap items-center gap-2 text-footnote">
              <b>v{row.revision} · {operations[row.op] ?? row.op}</b>
              <span className="text-caption text-ink-tertiary tabular-nums">{formatTime(row.created_at)}</span>
              {onRollback && row.revision < revision && row.after?.status === 'active' && !row.after.conflict_note && (
                <WriteOnly perm="agent.chat" namespace="">
                  <ZwButton size="xs" variant="tinted" className="ml-auto"
                    onClick={() => confirm({
                      title: `恢复到 v${row.revision}？`, description: '将从此版本生成新的手动保护版本。当前历史仍会保留。',
                      confirmLabel: '确认回滚', onConfirm: () => onRollback(row.revision),
                    })}>恢复到此版本</ZwButton>
                </WriteOnly>
              )}
            </div>
            <div className="grid gap-2 sm:grid-cols-2">
              <Snapshot label="变更前" item={row.before} />
              <Snapshot label="变更后" item={row.after} />
            </div>
            {row.reason && <div className="text-footnote text-ink-secondary break-words">原因 · {row.reason}</div>}
            {row.evidence_summary && <div className="text-footnote text-ink-secondary break-words">依据 · {row.evidence_summary}</div>}
            {row.session_id && <a target="_blank" rel="noopener noreferrer" className="text-caption text-[var(--cds-interact-text)] break-all"
              href={`/ai-assistant?session=${encodeURIComponent(row.session_id)}`}>查看来源会话 · {row.session_id}</a>}
          </section>
        ))}
        {loading && <ZwSkeleton className="w-full h-20" />}
        {error && <ErrorState message={error} retry={() => { setLoading(true); setAttempt((n) => n + 1) }} />}
        {!error && !loading && rows.length === 0 && <div className="text-footnote text-ink-tertiary">没有可查看的修订记录</div>}
        {more && !error && <ZwButton size="sm" disabled={loading} onClick={() => {
          setLoading(true)
          setCursor(rows.at(-1)?.revision)
        }}>加载更早版本</ZwButton>}
      </div>
    </DialogModal>
  )
}
