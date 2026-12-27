// 5.1 流式双模差异对比视图 (StreamingDiffViewer) —— Open Claude UI (CDS 2.0)
// 支持 Unified (统一) 与 Split (分屏) 两种视图模式切换，
// 采用 --diffs-addition-bg / --diffs-deletion-bg 语义令牌与 tabular-nums 行号锁定。
import React, { useMemo, useState } from 'react'
import { computeLineDiff, parseGitDiff, toSplitDiffRows } from '../../lib/diff'
import type { DiffLine } from '../../lib/diff'
import { highlightCodeSafe } from '../../lib/hljs'
import { CopyButton } from './CopyButton'
import { SegmentedControl } from './SegmentedControl'
import { RewriteDiff } from '../motion/RewriteDiff'
import type { HunkDecision } from '../motion/RewriteDiff'

export interface StreamingDiffViewerProps {
  filename?: string
  language?: string
  oldText?: string
  newText?: string
  rawDiff?: string
  defaultViewMode?: 'unified' | 'split'
  maxHeight?: number | string
  contextLines?: number
  /** Post-stream optional hunk review mode (accept/reject/undo). */
  reviewable?: boolean
  onHunkDecisionsChange?: (decisions: Record<number, HunkDecision>) => void
  style?: React.CSSProperties
}

export function StreamingDiffViewer({
  filename = 'manifest.yaml',
  language = 'yaml',
  oldText = '',
  newText = '',
  rawDiff,
  defaultViewMode = 'unified',
  maxHeight = 520,
  contextLines,
  reviewable = false,
  onHunkDecisionsChange,
  style,
}: StreamingDiffViewerProps): React.JSX.Element {
  const [viewMode, setViewMode] = useState<'unified' | 'split'>(defaultViewMode)
  const [hunkDecisions, setHunkDecisions] = useState<Record<number, HunkDecision>>({})

  const updateHunk = (idx: number, next?: HunkDecision) => {
    setHunkDecisions((prev) => {
      const updated = { ...prev }
      if (next) updated[idx] = next
      else delete updated[idx]
      onHunkDecisionsChange?.(updated)
      return updated
    })
  }

  const diffLines: DiffLine[] = useMemo(() => {
    if (rawDiff !== undefined && rawDiff.trim().length > 0) {
      return parseGitDiff(rawDiff)
    }
    return computeLineDiff(oldText, newText, contextLines)
  }, [rawDiff, oldText, newText, contextLines])

  const stats = useMemo(() => {
    let additions = 0
    let deletions = 0
    for (const line of diffLines) {
      if (line.type === 'addition') additions++
      else if (line.type === 'deletion') deletions++
    }
    return { additions, deletions }
  }, [diffLines])

  const splitRows = useMemo(
    () => (viewMode === 'split' ? toSplitDiffRows(diffLines) : []),
    [viewMode, diffLines],
  )

  const copyContent = useMemo(() => {
    if (newText) return newText
    return diffLines
      .map((l) => `${l.type === 'addition' ? '+' : l.type === 'deletion' ? '-' : ' '}${l.content}`)
      .join('\n')
  }, [newText, diffLines])

  const isIdentical = stats.additions === 0 && stats.deletions === 0

  return (
    <div
      data-cds="StreamingDiffViewer"
      data-reviewable={reviewable ? 'true' : undefined}
      style={{
        borderRadius: 'var(--radius-xl, 12px)',
        background: 'var(--cds-surface-2)',
        boxShadow: 'var(--cds-panel-shadow)',
        overflow: 'hidden',
        ...style,
      }}
    >
      {reviewable && !isIdentical && (
        <div className="flex items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--cds-border-subtle)] bg-[var(--cds-surface-2)] text-caption">
          <span className="text-[var(--cds-text-tertiary)]">变更审阅</span>
          <RewriteDiff
            hunkIndex={0}
            decision={hunkDecisions[0]}
            onAccept={(idx) => updateHunk(idx, 'accepted')}
            onReject={(idx) => updateHunk(idx, 'rejected')}
            onUndo={(idx) => updateHunk(idx, undefined)}
          />
        </div>
      )}
      {/* 顶部工具栏 */}
      <div
        style={{
          minHeight: 40,
          padding: '6px 12px',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 10,
          flexWrap: 'wrap',
          background: 'var(--cds-surface-3)',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 10, minWidth: 0 }}>
          <span
            className="line-clamp-1"
            style={{
              fontFamily: 'var(--font-anthropic-mono)',
              fontSize: 12,
              fontWeight: 'var(--cds-wght-semibold, 580)',
              color: 'var(--cds-text-primary)',
            }}
          >
            {filename}
          </span>
          <span
            className="tabular-nums"
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 6,
              fontSize: 12,
              fontFamily: 'var(--font-anthropic-mono)',
            }}
          >
            <span
              style={{
                padding: '1px 6px',
                borderRadius: 4,
                background: 'var(--diffs-addition-bg)',
                color: 'var(--diffs-addition-fg)',
                fontWeight: 600,
              }}
            >
              +{stats.additions}
            </span>
            <span
              style={{
                padding: '1px 6px',
                borderRadius: 4,
                background: 'var(--diffs-deletion-bg)',
                color: 'var(--diffs-deletion-fg)',
                fontWeight: 600,
              }}
            >
              -{stats.deletions}
            </span>
          </span>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <SegmentedControl<'unified' | 'split'>
            size="sm"
            value={viewMode}
            onChange={setViewMode}
            options={[
              { value: 'unified', label: '统一 (Unified)' },
              { value: 'split', label: '分屏 (Split)' },
            ]}
          />
          <CopyButton text={copyContent} size="xs" />
        </div>
      </div>

      {/* 主体区 */}
      {isIdentical ? (
        <div
          style={{
            padding: '32px 20px',
            textAlign: 'center',
            color: 'var(--cds-text-tertiary)',
            fontSize: 13,
          }}
        >
          内容完全一致，无差异行
        </div>
      ) : viewMode === 'unified' ? (
        <div
          className="cds-scroll-mask-y"
          style={{
            maxHeight,
            overflowY: 'auto',
            overflowX: 'auto',
            fontFamily: 'var(--font-anthropic-mono)',
            fontSize: 12,
            lineHeight: 1.55,
          }}
        >
          <div
            style={{
              display: 'grid',
              gridTemplateColumns: '42px 42px 22px minmax(0, 1fr)',
              width: '100%',
            }}
          >
            {diffLines.map((line, idx) => {
              const rowBg =
                line.type === 'addition'
                  ? 'var(--diffs-addition-bg)'
                  : line.type === 'deletion'
                    ? 'var(--diffs-deletion-bg)'
                    : 'transparent'
              const markerColor =
                line.type === 'addition'
                  ? 'var(--diffs-addition-fg)'
                  : line.type === 'deletion'
                    ? 'var(--diffs-deletion-fg)'
                    : 'var(--cds-text-muted)'
              const marker =
                line.type === 'addition' ? '+' : line.type === 'deletion' ? '-' : ' '
              const html = highlightCodeSafe(line.content, language)

              return (
                <React.Fragment key={idx}>
                  <span
                    className="tabular-nums"
                    style={{
                      padding: '1px 6px',
                      textAlign: 'right',
                      color: 'var(--cds-text-muted)',
                      background: rowBg,
                      userSelect: 'none',
                      fontSize: 11,
                    }}
                  >
                    {line.oldLineNumber ?? ''}
                  </span>
                  <span
                    className="tabular-nums"
                    style={{
                      padding: '1px 6px',
                      textAlign: 'right',
                      color: 'var(--cds-text-muted)',
                      background: rowBg,
                      borderRight: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
                      userSelect: 'none',
                      fontSize: 11,
                    }}
                  >
                    {line.newLineNumber ?? ''}
                  </span>
                  <span
                    style={{
                      padding: '1px 0',
                      textAlign: 'center',
                      color: markerColor,
                      background: rowBg,
                      fontWeight: 600,
                      userSelect: 'none',
                    }}
                  >
                    {marker}
                  </span>
                  <span
                    className="overflow-wrap-anywhere"
                    style={{
                      padding: '1px 12px 1px 4px',
                      background: rowBg,
                      whiteSpace: 'pre-wrap',
                      color: 'var(--cds-text-primary)',
                    }}
                    dangerouslySetInnerHTML={{ __html: html || ' ' }}
                  />
                </React.Fragment>
              )
            })}
          </div>
        </div>
      ) : (
        <div
          className="cds-scroll-mask-y"
          style={{
            maxHeight,
            overflowY: 'auto',
            overflowX: 'auto',
            fontFamily: 'var(--font-anthropic-mono)',
            fontSize: 12,
            lineHeight: 1.55,
          }}
        >
          <div
            style={{
              display: 'grid',
              gridTemplateColumns: '38px 18px minmax(0, 1fr) 38px 18px minmax(0, 1fr)',
              width: '100%',
            }}
          >
            {splitRows.map((row, idx) => {
              const left = row.left
              const right = row.right
              const leftBg =
                left?.type === 'deletion'
                  ? 'var(--diffs-deletion-bg)'
                  : left
                    ? 'transparent'
                    : 'var(--cds-surface-3)'
              const rightBg =
                right?.type === 'addition'
                  ? 'var(--diffs-addition-bg)'
                  : right
                    ? 'transparent'
                    : 'var(--cds-surface-3)'

              return (
                <React.Fragment key={idx}>
                  {/* 左栏（旧版本） */}
                  <span
                    className="tabular-nums"
                    style={{
                      padding: '1px 6px',
                      textAlign: 'right',
                      color: 'var(--cds-text-muted)',
                      background: leftBg,
                      userSelect: 'none',
                      fontSize: 11,
                    }}
                  >
                    {left?.oldLineNumber ?? ''}
                  </span>
                  <span
                    style={{
                      textAlign: 'center',
                      color:
                        left?.type === 'deletion'
                          ? 'var(--diffs-deletion-fg)'
                          : 'var(--cds-text-muted)',
                      background: leftBg,
                      fontWeight: 600,
                      userSelect: 'none',
                    }}
                  >
                    {left?.type === 'deletion' ? '-' : ' '}
                  </span>
                  <span
                    className="overflow-wrap-anywhere"
                    style={{
                      padding: '1px 10px 1px 4px',
                      background: leftBg,
                      whiteSpace: 'pre-wrap',
                      color: 'var(--cds-text-primary)',
                      borderRight: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
                    }}
                    dangerouslySetInnerHTML={{
                      __html: left ? highlightCodeSafe(left.content, language) || ' ' : ' ',
                    }}
                  />

                  {/* 右栏（新版本） */}
                  <span
                    className="tabular-nums"
                    style={{
                      padding: '1px 6px',
                      textAlign: 'right',
                      color: 'var(--cds-text-muted)',
                      background: rightBg,
                      userSelect: 'none',
                      fontSize: 11,
                    }}
                  >
                    {right?.newLineNumber ?? ''}
                  </span>
                  <span
                    style={{
                      textAlign: 'center',
                      color:
                        right?.type === 'addition'
                          ? 'var(--diffs-addition-fg)'
                          : 'var(--cds-text-muted)',
                      background: rightBg,
                      fontWeight: 600,
                      userSelect: 'none',
                    }}
                  >
                    {right?.type === 'addition' ? '+' : ' '}
                  </span>
                  <span
                    className="overflow-wrap-anywhere"
                    style={{
                      padding: '1px 10px 1px 4px',
                      background: rightBg,
                      whiteSpace: 'pre-wrap',
                      color: 'var(--cds-text-primary)',
                    }}
                    dangerouslySetInnerHTML={{
                      __html: right ? highlightCodeSafe(right.content, language) || ' ' : ' ',
                    }}
                  />
                </React.Fragment>
              )
            })}
          </div>
        </div>
      )}
    </div>
  )
}
