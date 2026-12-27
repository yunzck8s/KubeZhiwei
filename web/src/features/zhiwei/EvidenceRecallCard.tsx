// 知微台受管归档证据回查卡片（EvidenceRecallCard）· CDS 4.0
// 仅接收服务端签发的 ref_id（禁止接受任意文件路径），按关键字/偏移分页回查 <= 8 KiB 切片。
import { useState } from 'react'
import { AlertTriangle, Archive, ChevronDown, ChevronRight, Lock, Search, SearchX } from 'lucide-react'
import {
  extractArchivedRefsFromTools,
  isArchiveForbiddenError,
  isArchiveGoneError,
  isArchiveNotFoundError,
  recallSessionArchive,
} from '../../api/aiPlugins.ts'
import type { ArtifactRecallResponse, ToolRefLike } from '../../api/aiPlugins.ts'
import { Input } from '../../components/ui/input'
import { Spinner } from '../../components/ui'
import { formatTime } from '../../lib/format'
import { ZwBadge, ZwButton, ZwCard } from './ui/primitives'

export interface EvidenceRecallCardProps {
  sessionId: string
  refId: string
  sourceTool?: string
  defaultExpanded?: boolean
  recallFn?: typeof recallSessionArchive
}

type RecallErrorState =
  | { kind: 'gone'; message: string }
  | { kind: 'forbidden'; message: string }
  | { kind: 'not_found'; message: string }
  | { kind: 'other'; message: string }

function fmtBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '0 B'
  if (n < 1024) return `${n} B`
  return `${(n / 1024).toFixed(1)} KiB`
}

export function EvidenceRecallCard({
  sessionId,
  refId,
  sourceTool,
  defaultExpanded = false,
  recallFn = recallSessionArchive,
}: EvidenceRecallCardProps) {
  const [expanded, setExpanded] = useState(defaultExpanded)
  const [keyword, setKeyword] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<RecallErrorState | null>(null)
  const [slice, setSlice] = useState<ArtifactRecallResponse | null>(null)

  const fetchSlice = async (opts?: { offset?: number; append?: boolean; kw?: string }) => {
    const nextOffset = opts?.offset ?? 0
    const kw = (opts?.kw ?? keyword).trim()
    setLoading(true)
    setError(null)
    try {
      const res = await recallFn(sessionId, {
        ref_id: refId,
        ...(kw ? { keyword: kw } : {}),
        offset: nextOffset,
        limit: 8192,
      })
      setSlice((prev) =>
        opts?.append && prev
          ? {
              ...res,
              content: prev.content + res.content,
              returned_bytes: prev.returned_bytes + res.returned_bytes,
            }
          : res,
      )
    } catch (e) {
      if (isArchiveGoneError(e)) {
        setError({
          kind: 'gone',
          message: '归档内容已过期或已被淘汰（410），请重新执行原工具获取最新证据。',
        })
      } else if (isArchiveForbiddenError(e)) {
        setError({
          kind: 'forbidden',
          message: '当前账号缺少源工具访问权限，无法回查此归档（403）。',
        })
      } else if (isArchiveNotFoundError(e)) {
        setError({
          kind: 'not_found',
          message: '未找到对应的归档记录（404），可能属于其他会话或已被清理。',
        })
      } else {
        setError({
          kind: 'other',
          message: (e as Error).message || '回查归档失败，请稍后重试。',
        })
      }
    } finally {
      setLoading(false)
    }
  }

  const toggleExpand = () => {
    const next = !expanded
    setExpanded(next)
    if (next && !slice && !error && !loading) {
      void fetchSlice({ offset: 0 })
    }
  }

  return (
    <ZwCard data-cds="EvidenceRecallCard" className="px-3 py-2 flex flex-col gap-2">
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <button
          type="button"
          onClick={toggleExpand}
          aria-expanded={expanded}
          className="inline-flex items-center gap-1.5 min-w-0 border-0 bg-transparent p-0 text-left cursor-pointer"
        >
          {expanded ? (
            <ChevronDown size={13} className="text-ink-tertiary shrink-0" aria-hidden="true" />
          ) : (
            <ChevronRight size={13} className="text-ink-tertiary shrink-0" aria-hidden="true" />
          )}
          <Archive size={13} className="text-[var(--cds-interact-text)] shrink-0" aria-hidden="true" />
          <span className="text-footnote font-medium text-ink">证据归档</span>
          <span className="font-mono text-caption text-ink-secondary truncate">{refId}</span>
          {(sourceTool || slice?.source_tool) && (
            <ZwBadge tone="neutral">{slice?.source_tool || sourceTool}</ZwBadge>
          )}
        </button>

        <div className="flex items-center gap-2 shrink-0">
          {slice && (
            <span className="text-caption text-ink-muted tabular-nums">
              {fmtBytes(slice.returned_bytes)} / {fmtBytes(slice.total_bytes)}
            </span>
          )}
          <ZwButton
            size="xxs"
            variant="tinted"
            loading={loading}
            onClick={() => {
              if (!expanded) setExpanded(true)
              void fetchSlice({ offset: 0 })
            }}
          >
            {loading ? '读取中…' : expanded ? '重新回查' : '回查归档'}
          </ZwButton>
        </div>
      </div>

      {expanded && (
        <div className="flex flex-col gap-2 pt-0.5">
          <div className="flex items-center gap-2">
            <div className="flex-1 min-w-0">
              <Input
                size="sm"
                aria-label="按关键字过滤归档"
                value={keyword}
                placeholder="输入关键字过滤（可选）"
                onValueChange={setKeyword}
                onKeyDown={(e) => {
                  if (e.nativeEvent.isComposing || e.keyCode === 229) return
                  if (e.key === 'Enter') {
                    e.preventDefault()
                    void fetchSlice({ offset: 0 })
                  }
                }}
              />
            </div>
            <ZwButton
              size="xs"
              variant="secondary"
              disabled={loading}
              onClick={() => void fetchSlice({ offset: 0 })}
            >
              <Search size={12} aria-hidden="true" />
              检索
            </ZwButton>
          </div>

          {loading && !slice && (
            <div className="flex items-center gap-2 py-2 text-footnote text-ink-tertiary">
              <Spinner size={12} />
              <span>正在受限读取归档片段…</span>
            </div>
          )}

          {error && (
            <div
              role="alert"
              data-error-kind={error.kind}
              className={
                error.kind === 'gone'
                  ? 'flex items-start gap-2 rounded-cds-sm bg-[var(--cds-tint-warning)] px-3 py-2 text-footnote text-[var(--cds-warning)]'
                  : error.kind === 'forbidden'
                    ? 'flex items-start gap-2 rounded-cds-sm bg-[var(--cds-tint-error)] px-3 py-2 text-footnote text-[var(--cds-error)]'
                    : 'flex items-start gap-2 rounded-cds-sm bg-[var(--cds-surface-3)] px-3 py-2 text-footnote text-ink-secondary'
              }
            >
              {error.kind === 'gone' ? (
                <AlertTriangle size={14} aria-hidden="true" className="shrink-0 mt-0.5" />
              ) : error.kind === 'forbidden' ? (
                <Lock size={14} aria-hidden="true" className="shrink-0 mt-0.5" />
              ) : (
                <SearchX size={14} aria-hidden="true" className="shrink-0 mt-0.5" />
              )}
              <span>{error.message}</span>
            </div>
          )}

          {slice && !error && (
            <div className="flex flex-col gap-1.5">
              <div className="flex items-center justify-between gap-2 flex-wrap text-caption text-ink-muted tabular-nums">
                <div className="flex items-center gap-2 flex-wrap">
                  <span>校验 {slice.sha256 ? slice.sha256.slice(0, 12) : '—'}</span>
                  {slice.source_truncated && (
                    <ZwBadge tone="warning">源输出已截断</ZwBadge>
                  )}
                </div>
                {slice.expires_at && <span>过期时间：{formatTime(slice.expires_at)}</span>}
              </div>

              <pre className="m-0 max-h-64 overflow-auto rounded-cds-sm bg-[var(--cds-surface-0)] px-3 py-2 font-mono text-caption text-ink-secondary whitespace-pre-wrap break-all">
                {slice.content || '（当前偏移或关键字下无匹配内容）'}
              </pre>

              {slice.next_offset != null && (
                <div className="flex justify-end">
                  <ZwButton
                    size="xs"
                    variant="secondary"
                    loading={loading}
                    onClick={() => void fetchSlice({ offset: slice.next_offset ?? 0, append: true })}
                  >
                    加载下一段（offset {slice.next_offset}）
                  </ZwButton>
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </ZwCard>
  )
}

export function MessageEvidenceRecallList({
  sessionId,
  tools,
}: {
  sessionId: string
  tools: ReadonlyArray<ToolRefLike>
}) {
  const refs = extractArchivedRefsFromTools(tools)
  if (!sessionId || refs.length === 0) return null
  return (
    <div className="zw-prose-measure mt-2 flex flex-col gap-1.5" data-cds="MessageEvidenceRecallList">
      {refs.map((r) => (
        <EvidenceRecallCard
          key={`${sessionId}:${r.refId}`}
          sessionId={sessionId}
          refId={r.refId}
          sourceTool={r.sourceTool}
        />
      ))}
    </div>
  )
}
