// 统一日志探索器 —— 高密度日志流表格视图与 Options 控制浮层（CDS 2.0）
import { useEffect, useMemo, useRef } from 'react'
import type { CSSProperties } from 'react'
import {
  ArrowDown,
  ArrowDownWideNarrow,
  ArrowUpNarrowWide,
  ChartColumn,
  ChevronDown,
  CirclePlay,
  Eraser,
  Pause,
  Settings,
  Share2,
} from 'lucide-react'
import type { LogStatus, LogTailMode, LogViewMode, UnifiedLogEntry } from '../../api/logsTypes'
import { CdsButton, EmptyState, ErrorState, MiddleEllipsisMono, SegmentedControl, SkeletonSweep, StatusDot } from '../../components/ui'
import type { StatusDotKind } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { Checkbox } from '../../components/ui/checkbox'
import { Popover, PopoverContent, PopoverTrigger } from '../../components/ui/popover'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useClaudeScrollPinning } from '../../hooks/useClaudeScrollPinning'
import { ToolbarDynamic } from '../../components/motion/ToolbarDynamic'
import type { extractHighlightMatchers } from '../../lib/keywordExpr'
import { useLogHighlight } from '../../lib/logHighlight'
import { LogExportPopover, type LogExportContext } from './LogExportPopover'
import type { InlineContextSize, InlineDisplayItem } from './useInlineContextMap'

// eslint-disable-next-line react-refresh/only-export-components
export const DEFAULT_LOG_COLUMNS: string[] = ['timestamp', 'status', 'service', 'target', 'message']
export type LogLineMode = 'single' | 'clamp3' | 'wrap'

export interface LogTableViewProps {
  viewMode: LogViewMode
  onViewModeChange: (m: LogViewMode) => void
  entries: UnifiedLogEntry[]
  loading: boolean
  error?: string | null
  tookMs?: number
  backend?: string
  warnings?: string[]
  hasMore?: boolean
  loadingMore?: boolean
  onLoadMore?: () => void
  selectedKey?: string | null
  onSelectEntry: (entry: UnifiedLogEntry) => void
  columns: string[]
  onColumnsChange: (cols: string[]) => void
  availableColumns: string[]
  limit: number
  onLimitChange: (n: number) => void
  inlineContextSize: InlineContextSize
  onInlineContextSizeChange: (n: InlineContextSize) => void
  inlineDisplayItems?: Array<InlineDisplayItem<UnifiedLogEntry>>
  onBindInlineHitRef?: (hitKey: string, el: HTMLDivElement | null) => void
  onCopyShareLink: () => void
  liveTail: boolean
  liveTailPaused: boolean
  liveTailMode?: LogTailMode
  liveTailConnected: boolean
  bufferedCount: number
  onToggleLivePause: () => void
  onClearLiveEntries?: () => void
  sortAsc: boolean
  onToggleSort: () => void
  searchMatchers: ReturnType<typeof extractHighlightMatchers>
  lineMode?: LogLineMode
  onLineModeChange?: (mode: LogLineMode) => void
  histogramVisible?: boolean
  onToggleHistogram?: () => void
  exportContext?: LogExportContext
  outlierSlot?: React.ReactNode
  children?: React.ReactNode
}

const COLUMN_META: Record<string, { header: string; option: string; width?: number }> = {
  timestamp: { header: 'DATE', option: '时间 (timestamp)', width: 108 },
  status: { header: 'STATUS', option: '状态 (status)', width: 80 },
  service: { header: 'SERVICE', option: '服务 (service)', width: 138 },
  target: { header: 'HOST / TARGET', option: '目标 (host / target)', width: 200 },
  source: { header: 'SOURCE', option: '来源 (source)', width: 96 },
  host: { header: 'HOST', option: '节点 / 主机 (host)', width: 132 },
  namespace: { header: 'NS', option: '命名空间 (namespace)', width: 120 },
  pod: { header: 'POD', option: 'Pod (pod)', width: 168 },
  container: { header: 'CONTAINER', option: '容器 (container)', width: 120 },
  stream: { header: 'STREAM', option: '输出流 (stream)', width: 76 },
  trace_id: { header: 'TRACE ID', option: '链路 (trace_id)', width: 140 },
  message: { header: 'CONTENT', option: '日志正文 (message)' },
}

const STATUS_BADGE: Record<LogStatus, { kind: StatusDotKind; label: string; color: string; bg: string }> = {
  error: { kind: 'error', label: 'ERROR', color: 'var(--cds-error)', bg: 'var(--cds-tint-error)' },
  warn: { kind: 'warning', label: 'WARN', color: 'var(--cds-warning)', bg: 'var(--cds-tint-warning)' },
  info: { kind: 'running', label: 'INFO', color: 'var(--cds-info)', bg: 'var(--cds-tint-info)' },
  debug: { kind: 'muted', label: 'DEBUG', color: 'var(--cds-text-tertiary)', bg: 'var(--cds-alpha-1)' },
  ok: { kind: 'ready', label: 'OK', color: 'var(--cds-success)', bg: 'var(--cds-tint-success)' },
}

const TAIL_MODE_LABEL: Record<LogTailMode, string> = {
  k8s_pod: 'Pod 原生流',
  vlog_tail: 'VLog 流式',
  loki_tail: 'Loki 流式',
  poll_fallback: '增量轮询',
}

const POP_LABEL: CSSProperties = { fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)', marginBottom: 6 }
const ELLIPSIS_CELL: CSSProperties = { flex: 'none', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', paddingTop: 1 }

// eslint-disable-next-line react-refresh/only-export-components
export function getLogEntryKey(entry: UnifiedLogEntry): string {
  return `${entry.timestamp}|${entry.source}|${entry.service}|${entry.target}|${entry.message}`
}

function fmtShortTime(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso || '—'
  const p2 = (n: number) => String(n).padStart(2, '0')
  return `${p2(d.getHours())}:${p2(d.getMinutes())}:${p2(d.getSeconds())}.${String(d.getMilliseconds()).padStart(3, '0')}`
}

function resolveCellValue(entry: UnifiedLogEntry, col: string): string {
  switch (col) {
    case 'source': return entry.source || '—'
    case 'host': return entry.host || '—'
    case 'namespace': return entry.namespace || '—'
    case 'pod': return entry.pod || '—'
    case 'container': return entry.container || '—'
    case 'stream': return entry.stream || '—'
    case 'trace_id': return entry.trace_id || '—'
    default: {
      const k = col.startsWith('@') ? col.slice(1) : col
      return entry.fields?.[k] ?? entry.fields?.[col] ?? '—'
    }
  }
}

export function LogTableView({
  viewMode, onViewModeChange, entries, loading, error, tookMs, backend, warnings,
  hasMore, loadingMore, onLoadMore, selectedKey, onSelectEntry,
  columns, onColumnsChange, availableColumns, limit, onLimitChange,
  inlineContextSize, onInlineContextSizeChange, inlineDisplayItems, onBindInlineHitRef, onCopyShareLink,
  liveTail, liveTailPaused, liveTailMode, liveTailConnected, bufferedCount,
  onToggleLivePause, onClearLiveEntries, sortAsc, onToggleSort, searchMatchers,
  lineMode = 'single', onLineModeChange, histogramVisible = true, onToggleHistogram, exportContext, outlierSlot, children,
}: LogTableViewProps) {
  const { highlightExpr } = useLogHighlight()
  const scrollPinning = useClaudeScrollPinning<HTMLDivElement>()
  const { onItemAppended, scrollToBottom } = scrollPinning
  const prevLiveTailRef = useRef(liveTail)
  const prevTailSigRef = useRef('')
  const prevLenRef = useRef(entries.length)
  const tailEdge = entries.length > 0 ? getLogEntryKey(entries[sortAsc ? entries.length - 1 : 0]) : ''
  const tailSig = `${entries.length}:${tailEdge}`

  useEffect(() => {
    if (liveTail && !prevLiveTailRef.current && sortAsc) {
      scrollToBottom(false)
    }
    prevLiveTailRef.current = liveTail
  }, [liveTail, scrollToBottom, sortAsc])

  useEffect(() => {
    const prevLen = prevLenRef.current
    const prevSig = prevTailSigRef.current
    prevLenRef.current = entries.length
    prevTailSigRef.current = tailSig
    if (liveTail && !liveTailPaused && sortAsc && entries.length > 0 && tailSig !== prevSig) {
      onItemAppended(Math.max(1, entries.length - prevLen))
    }
  }, [entries.length, liveTail, liveTailPaused, onItemAppended, sortAsc, tailSig])

  const activeColumns = useMemo(() => (columns.length > 0 ? columns : DEFAULT_LOG_COLUMNS), [columns])
  const allColumnOptions = useMemo(() => {
    const seen = new Set<string>()
    const out: string[] = []
    for (const c of [...DEFAULT_LOG_COLUMNS, ...availableColumns, ...activeColumns]) {
      if (c && !seen.has(c)) { seen.add(c); out.push(c) }
    }
    return out
  }, [activeColumns, availableColumns])

  const toggleColumn = (col: string, checked: boolean) => {
    if (checked) {
      if (!activeColumns.includes(col)) onColumnsChange([...activeColumns, col])
      return
    }
    if (activeColumns.length > 1) onColumnsChange(activeColumns.filter((c) => c !== col))
  }

  const optionsPopover = (
    <div style={{ width: 288, display: 'flex', flexDirection: 'column', gap: 12 }}>
      {onLineModeChange && (
        <div>
          <div style={POP_LABEL}>行显示模式</div>
          <SegmentedControl<LogLineMode>
            size="sm"
            block
            value={lineMode}
            onChange={onLineModeChange}
            options={[{ value: 'single', label: '单行' }, { value: 'clamp3', label: '3 行' }, { value: 'wrap', label: '换行' }]}
          />
        </div>
      )}
      <div>
        <div style={POP_LABEL}>行内上下文 (grep -C)</div>
        <SegmentedControl<InlineContextSize>
          size="sm" block value={inlineContextSize} onChange={onInlineContextSizeChange}
          options={[{ value: 0, label: '关闭' }, { value: 3, label: '±3' }, { value: 5, label: '±5' }, { value: 10, label: '±10' }]}
        />
      </div>
      <div>
        <div style={POP_LABEL}>单次查询条数上限</div>
        <SegmentedControl<number>
          size="sm" block value={limit} onChange={onLimitChange}
          options={[{ value: 200, label: '200' }, { value: 500, label: '500' }, { value: 1000, label: '1000' }]}
        />
      </div>
      <div>
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 6 }}>
          <span style={{ ...POP_LABEL, marginBottom: 0 }}>展示列配置</span>
          <button
            type="button"
            onClick={() => onColumnsChange(DEFAULT_LOG_COLUMNS)}
            style={{ border: 'none', background: 'transparent', padding: 0, fontSize: 11, color: 'var(--cds-interact-text)', cursor: 'pointer' }}
          >
            恢复默认
          </button>
        </div>
        <div className="cds-scroll-mask-y" style={{ maxHeight: 185, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: 4 }}>
          {allColumnOptions.map((col) => {
            const checked = activeColumns.includes(col)
            return (
              <label key={col} style={{ display: 'flex', alignItems: 'center', gap: 8, minHeight: 22, fontSize: 12, cursor: 'pointer' }}>
                <Checkbox checked={checked} disabled={checked && activeColumns.length <= 1} onCheckedChange={(c) => toggleColumn(col, c)} />
                <span style={{ fontFamily: col.startsWith('@') ? 'var(--font-anthropic-mono)' : undefined }}>
                  {COLUMN_META[col]?.option ?? col}
                </span>
              </label>
            )
          })}
        </div>
      </div>
      <CdsButton variant="secondary" size="xs" icon={<Share2 size={14} aria-hidden="true" />} onClick={onCopyShareLink} style={{ width: '100%' }}>
        复制分享链接
      </CdsButton>
    </div>
  )

  const pendingNewCount = bufferedCount > 0 ? bufferedCount : scrollPinning.unreadCount
  const showBackToLatest =
    viewMode === 'list' &&
    ((sortAsc && !scrollPinning.isPinned && pendingNewCount > 0) || (liveTail && liveTailPaused && bufferedCount > 0))
  const useInlineItems = inlineContextSize > 0 && Array.isArray(inlineDisplayItems) && inlineDisplayItems.length > 0
  const tailModeText = liveTailMode ? TAIL_MODE_LABEL[liveTailMode] : 'Live Tail'

  const cellPadTop = lineMode === 'single' ? 0 : 1
  const renderCell = (col: string, entry: UnifiedLogEntry, isCtx: boolean, offset?: number) => {
    const st = STATUS_BADGE[entry.status] ?? STATUS_BADGE.info
    if (col === 'timestamp') {
      return (
        <SimpleTooltip key={col} title={entry.timestamp}>
          <span className="logs-row-ts" style={{ width: 108, color: isCtx ? 'var(--cds-text-muted)' : 'var(--cds-text-tertiary)' }}>
            {fmtShortTime(entry.timestamp)}
          </span>
        </SimpleTooltip>
      )
    }
    if (col === 'status') {
      if (isCtx && offset !== undefined) {
        return (
          <span key={col} className="tabular-nums" style={{ width: 80, flex: 'none', fontFamily: 'var(--font-anthropic-mono)', fontSize: 11, color: 'var(--cds-text-muted)', paddingTop: lineMode === 'single' ? 0 : 2 }}>
            {offset > 0 ? `+${offset}` : String(offset)}
          </span>
        )
      }
      return (
        <span key={col} style={{ width: 80, flex: 'none', display: 'inline-flex', alignItems: 'center', gap: 5, paddingTop: lineMode === 'single' ? 0 : 2 }}>
          <StatusDot kind={st.kind} pulse={false} />
          <span className="tabular-nums" style={{ fontSize: 11, fontWeight: 600, fontFamily: 'var(--font-anthropic-mono)', padding: '0 5px', borderRadius: 'var(--radius-sm)', background: st.bg, color: st.color, lineHeight: '16px' }}>
            {st.label}
          </span>
        </span>
      )
    }
    if (col === 'service') {
      return (
        <SimpleTooltip key={col} title={entry.service || entry.source}>
          <span style={{ ...ELLIPSIS_CELL, paddingTop: cellPadTop, width: 138, fontSize: 12, fontWeight: 500, color: isCtx ? 'var(--cds-text-tertiary)' : 'var(--cds-text-primary)' }}>
            {entry.service || entry.source || '—'}
          </span>
        </SimpleTooltip>
      )
    }
    if (col === 'target') {
      return (
        <span key={col} className="cds-col-optional" style={{ width: 200, flex: 'none', minWidth: 0, paddingTop: cellPadTop }}>
          <MiddleEllipsisMono text={entry.target || entry.host || '—'} style={{ fontSize: 12, color: isCtx ? 'var(--cds-text-muted)' : 'var(--cds-interact-text)' }} />
        </span>
      )
    }
    if (col === 'message') {
      return (
        <div key={col} className="logs-row-msg" style={{ color: isCtx ? 'var(--cds-text-tertiary)' : undefined }}>
          {highlightExpr(entry.message, searchMatchers)}
        </div>
      )
    }
    const val = resolveCellValue(entry, col)
    return (
      <SimpleTooltip key={col} title={val}>
        <span className="cds-col-optional tabular-nums" style={{ ...ELLIPSIS_CELL, paddingTop: cellPadTop, width: COLUMN_META[col]?.width ?? 128, fontFamily: 'var(--font-anthropic-mono)', fontSize: 12, color: isCtx ? 'var(--cds-text-muted)' : 'var(--cds-text-secondary)' }}>
          {val}
        </span>
      </SimpleTooltip>
    )
  }

  return (
    <div className="logs-stream-panel">
      <div
        className="cds-toolbar-container"
        style={{
          display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: 8,
          padding: '5px 12px', borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          background: 'var(--cds-surface-2)', flexShrink: 0,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap', minWidth: 0 }}>
          <SegmentedControl<LogViewMode>
            size="sm" value={viewMode} onChange={onViewModeChange}
            options={[{ value: 'list', label: 'List' }, { value: 'patterns', label: 'Patterns' }, { value: 'analytics', label: 'Analytics' }]}
          />
          <ToolbarDynamic
            className="hidden xl:inline-flex shadow-none"
            items={[
              {
                id: 'dsl',
                label: 'DSL',
                icon: <Settings size={12} aria-hidden="true" />,
                content: (
                  <div className="max-w-[300px] text-caption leading-relaxed text-[var(--cds-text-secondary)]">
                    示例：<code className="font-mono text-[var(--cds-interact-text)]">status:error service:api -health</code>
                  </div>
                ),
              },
            ]}
          />
          <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
            {entries.length} 条{typeof tookMs === 'number' ? ` · ${tookMs} ms` : ''}
          </span>
          {backend && (
            <Badge size="sm" style={{ color: 'var(--cds-text-tertiary)', fontFamily: 'var(--font-anthropic-mono)' }}>
              {backend}
            </Badge>
          )}
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
          {liveTail && (
            <div style={{ display: 'inline-flex', alignItems: 'center', gap: 6, padding: '2px 8px', borderRadius: 'var(--radius-md)', background: 'var(--cds-surface-3)' }}>
              <StatusDot kind={liveTailConnected ? 'running' : 'warning'} pulse={liveTailConnected && !liveTailPaused} label={liveTailConnected ? tailModeText : `${tailModeText} · 已断开`} />
              <CdsButton size="xs" variant={liveTailPaused ? 'tinted' : 'secondary'} icon={liveTailPaused ? <CirclePlay size={14} aria-hidden="true" /> : <Pause size={14} aria-hidden="true" />} onClick={onToggleLivePause}>
                {liveTailPaused ? '继续' : '暂停'}
              </CdsButton>
              {onClearLiveEntries && (
                <CdsButton size="xs" variant="secondary" icon={<Eraser size={14} aria-hidden="true" />} onClick={onClearLiveEntries}>清空</CdsButton>
              )}
            </div>
          )}
          {onToggleHistogram && (
            <SimpleTooltip title={histogramVisible ? '隐藏时序分布图' : '显示时序分布图'}>
              <CdsButton
                size="xs"
                variant={histogramVisible ? 'tinted' : 'secondary'}
                aria-label={histogramVisible ? '隐藏时序分布图' : '显示时序分布图'}
                aria-pressed={histogramVisible}
                icon={<ChartColumn size={14} aria-hidden="true" />}
                onClick={onToggleHistogram}
                style={{ width: 'var(--cds-h-control--xs)', paddingInline: 0 }}
              />
            </SimpleTooltip>
          )}
          <SimpleTooltip title={sortAsc ? '当前：时间正序（点击切换倒序）' : '当前：时间倒序（点击切换正序）'}>
            <CdsButton size="xs" variant="secondary" icon={sortAsc ? <ArrowUpNarrowWide size={14} aria-hidden="true" /> : <ArrowDownWideNarrow size={14} aria-hidden="true" />} onClick={onToggleSort}>
              {sortAsc ? '正序' : '倒序'}
            </CdsButton>
          </SimpleTooltip>
          <LogExportPopover
            exportContext={exportContext}
            entries={entries}
            sortAsc={sortAsc}
            disabled={loading && entries.length === 0}
          />
          <Popover>
            <PopoverTrigger
              render={
                <CdsButton size="xs" variant="secondary" icon={<Settings size={14} aria-hidden="true" />} indicator={<ChevronDown size={12} aria-hidden="true" />}>
                  Options
                </CdsButton>
              }
            />
            <PopoverContent align="end">{optionsPopover}</PopoverContent>
          </Popover>
        </div>
      </div>

      {warnings && warnings.length > 0 && (
        <div style={{ padding: '6px 14px', borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
          <Alert tone="warning" showIcon title={warnings.join('；')} />
        </div>
      )}

      {viewMode === 'list' && outlierSlot}

      {viewMode !== 'list' ? (
        <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
          {children}
        </div>
      ) : error && entries.length === 0 ? (
        <div style={{ padding: 16 }}><ErrorState message={error} /></div>
      ) : (
        <>
          <div
            style={{
              display: 'flex', alignItems: 'center', gap: 10, padding: '4px 12px 4px 13px',
              background: 'var(--cds-surface-3)', borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border)',
              fontSize: 11, fontWeight: 600, letterSpacing: '0.03em', color: 'var(--cds-text-tertiary)',
              userSelect: 'none', flexShrink: 0,
            }}
          >
            {activeColumns.map((col) => {
              const meta = COLUMN_META[col]
              const isOptional = col === 'target' || (!meta && col !== 'message') || (meta && !DEFAULT_LOG_COLUMNS.includes(col))
              return (
                <span
                  key={col} className={isOptional ? 'cds-col-optional' : undefined}
                  style={col === 'message' ? { flex: 1, minWidth: 0 } : { ...ELLIPSIS_CELL, paddingTop: 0, width: meta?.width ?? 128 }}
                >
                  {meta?.header ?? col.toUpperCase()}
                </span>
              )
            })}
          </div>

          <div {...scrollPinning.containerProps} className="cds-scroll-mask-y" data-line-mode={lineMode} style={{ flex: 1, minHeight: 0, overflowY: 'auto' }}>
            {loading && entries.length === 0 ? (
              <div style={{ padding: '10px 14px', display: 'flex', flexDirection: 'column', gap: 10 }}>
                {Array.from({ length: 10 }).map((_, i) => <SkeletonSweep key={i} height={18} index={i} radius={4} />)}
              </div>
            ) : entries.length === 0 ? (
              <EmptyState variant="logs" title="暂无匹配日志" hint="尝试放宽时间范围、调整过滤条件或切换查询关键字" />
            ) : useInlineItems ? (
              inlineDisplayItems!.map((item) => {
                if (item.kind === 'divider') {
                  return (
                    <div key={item.key} style={{ padding: '3px 14px', fontSize: 11, fontFamily: 'var(--font-anthropic-mono)', color: 'var(--cds-text-muted)', background: 'var(--cds-surface-0)', borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)', textAlign: 'center' }}>
                      ⋯ 上下文片段分隔 ⋯
                    </div>
                  )
                }
                const entry = item.entry
                const isCtx = item.kind === 'context'
                const baseKey = getLogEntryKey(entry)
                const isSelected = selectedKey != null && (selectedKey === item.key || (item.kind === 'hit' && selectedKey === item.hitKey) || selectedKey === baseKey)
                return (
                  <div
                    key={item.key}
                    ref={item.kind === 'hit' && onBindInlineHitRef ? (el) => onBindInlineHitRef(item.hitKey, el) : undefined}
                    className="logs-row"
                    data-status={isCtx ? undefined : entry.status}
                    data-selected={isSelected ? 'true' : undefined}
                    style={isCtx ? { background: 'var(--cds-surface-1)', opacity: 0.84, borderLeftColor: 'var(--cds-border-strong)' } : undefined}
                    onClick={() => onSelectEntry(entry)}
                  >
                    {activeColumns.map((col) => renderCell(col, entry, isCtx, isCtx ? item.offsetFromAnchor : undefined))}
                  </div>
                )
              })
            ) : (
              entries.map((entry, idx) => {
                const baseKey = getLogEntryKey(entry)
                const rowKey = `${baseKey}#${idx}`
                const isSelected = selectedKey != null && (selectedKey === baseKey || selectedKey === rowKey)
                return (
                  <div
                    key={rowKey} className="logs-row" data-status={entry.status}
                    data-selected={isSelected ? 'true' : undefined} onClick={() => onSelectEntry(entry)}
                  >
                    {activeColumns.map((col) => renderCell(col, entry, false))}
                  </div>
                )
              })
            )}

            {!liveTail && hasMore && (
              <div style={{ padding: '12px 14px', display: 'flex', justifyContent: 'center' }}>
                <CdsButton size="xs" variant="secondary" loading={loadingMore} onClick={onLoadMore}>加载更早日志</CdsButton>
              </div>
            )}
          </div>

          {showBackToLatest && (
            <div style={{ position: 'absolute', bottom: 16, right: 20, zIndex: 12 }}>
              <CdsButton
                size="xs" variant="tinted" icon={<ArrowDown size={14} aria-hidden="true" />}
                onClick={() => { if (sortAsc) scrollToBottom(true); else scrollPinning.containerRef.current?.scrollTo({ top: 0, behavior: 'smooth' }); if (liveTailPaused) onToggleLivePause() }}
                style={{ borderRadius: 999, boxShadow: 'var(--cds-shadow-popover)' }}
              >
                <span className="tabular-nums">回到最新 ↓ (+{pendingNewCount} 条新日志)</span>
              </CdsButton>
            </div>
          )}
        </>
      )}
    </div>
  )
}
