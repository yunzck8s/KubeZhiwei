import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from 'react'
import { ArrowDown, ArrowUp, Copy, Crosshair, Maximize2, Minimize2, Search, X } from 'lucide-react'
import dayjs from 'dayjs'
import { queryLogContext } from '../../api/k8s'
import type { LogEntry } from '../../api/types'
import { SegmentedControl } from '../../components/cds/SegmentedControl'
import { CdsButton, Spinner } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Input } from '../../components/ui/input'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'
import { createTermItem, extractHighlightMatchers, stagesToExpr, createEmptyStage } from '../../lib/keywordExpr'
import { copyTextToClipboard } from '../../lib/clipboard'
import { parseLogLevel, useLogHighlight } from '../../lib/logHighlight'

const ICON_BTN_STYLE: CSSProperties = { width: 'var(--cds-h-control--xs)', paddingInline: 0 }

export interface LogContextTarget {
  cluster: string
  entry: LogEntry
  anchorOccurrence?: number
}

interface UnifiedContextLine {
  id: string
  timestamp: string
  stream: string
  message: string
}

export interface LogContextPanelProps {
  target: LogContextTarget
  mainMatchers: ReturnType<typeof extractHighlightMatchers>
  maximized: boolean
  onToggleMaximized: () => void
  onClose: () => void
  embedded?: boolean
}

const INITIAL_WINDOW = 25

export function LogContextPanel({
  target,
  mainMatchers,
  maximized,
  onToggleMaximized,
  onClose,
  embedded = false,
}: LogContextPanelProps) {
  const message = useMessage()
  const { highlightExpr, levelMark, errorColor } = useLogHighlight()

  const [streamFilter, setStreamFilter] = useState<'all' | 'stdout' | 'stderr'>('all')
  const [localSearch, setLocalSearch] = useState('')
  const [wrap, setWrap] = useState(true)

  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [lines, setLines] = useState<UnifiedContextLine[]>([])
  const [anchorIndex, setAnchorIndex] = useState<number>(-1)

  const [hasMoreBefore, setHasMoreBefore] = useState(false)
  const [hasMoreAfter, setHasMoreAfter] = useState(false)
  const [nextSkipBefore, setNextSkipBefore] = useState(0)
  const [nextSkipAfter, setNextSkipAfter] = useState(0)
  const [loadingBefore, setLoadingBefore] = useState(false)
  const [loadingAfter, setLoadingAfter] = useState(false)

  const scrollContainerRef = useRef<HTMLDivElement | null>(null)
  const anchorRowRef = useRef<HTMLDivElement | null>(null)
  const pendingScrollRestoreRef = useRef<{ prevHeight: number; prevTop: number } | null>(null)
  const shouldCenterAnchorRef = useRef(false)
  const seqRef = useRef(0)

  const targetIdentity = `${target.cluster}::${target.entry.namespace}::${target.entry.pod}::${target.entry.container}::${target.entry.timestamp}::${target.anchorOccurrence ?? 0}::${target.entry.message}`

  // Reset streamFilter when switching to a completely new anchor target
  const [prevTargetId, setPrevTargetId] = useState(targetIdentity)
  const effectiveStream = prevTargetId !== targetIdentity ? 'all' : streamFilter
  if (prevTargetId !== targetIdentity) {
    setPrevTargetId(targetIdentity)
    setStreamFilter('all')
  }

  const fetchKey = `${targetIdentity}::${effectiveStream}`
  const activeFetchKeyRef = useRef(fetchKey)
  const [prevFetchKey, setPrevFetchKey] = useState(fetchKey)
  if (prevFetchKey !== fetchKey) {
    setPrevFetchKey(fetchKey)
    setLoading(true)
    setLoadingBefore(false)
    setLoadingAfter(false)
    setError(null)
  }

  const toUnifiedLines = useCallback(
    (raw: LogEntry[], prefix: string): UnifiedContextLine[] =>
      raw.map((item, idx) => {
        seqRef.current += 1
        return {
          id: `${prefix}-${seqRef.current}-${idx}`,
          timestamp: item.timestamp,
          stream: item.stream,
          message: item.message,
        }
      }),
    [],
  )

  // Initial load around anchor
  useEffect(() => {
    activeFetchKeyRef.current = fetchKey
    let cancelled = false

    const run = async () => {
      try {
        const e = target.entry
        const res = await queryLogContext(
          { cluster: target.cluster },
          {
            namespace: e.namespace,
            pod: e.pod,
            container: e.container || undefined,
            stream: streamFilter === 'all' ? undefined : streamFilter,
            anchor_ts: e.timestamp,
            anchor_msg: e.message,
            anchor_occurrence: target.anchorOccurrence,
            before: INITIAL_WINDOW,
            after: INITIAL_WINDOW,
          },
        )
        if (cancelled) return
        const unified = toUnifiedLines(res.entries ?? [], 'init')
        setLines(unified)
        setAnchorIndex(res.anchor_index ?? -1)
        setHasMoreBefore(Boolean(res.has_more_before))
        setHasMoreAfter(Boolean(res.has_more_after))
        setNextSkipBefore(res.next_skip_before ?? 0)
        setNextSkipAfter(res.next_skip_after ?? 0)
        shouldCenterAnchorRef.current = true
      } catch (err) {
        if (cancelled) return
        setError(err instanceof Error ? err.message : String(err))
      } finally {
        if (!cancelled) setLoading(false)
      }
    }

    void run()
    return () => {
      cancelled = true
    }
  }, [fetchKey, streamFilter, target, targetIdentity, toUnifiedLines])

  // Preserve scroll position on prepend OR center anchor after initial load
  useLayoutEffect(() => {
    const scroller = scrollContainerRef.current
    if (pendingScrollRestoreRef.current && scroller) {
      const { prevHeight, prevTop } = pendingScrollRestoreRef.current
      pendingScrollRestoreRef.current = null
      const delta = scroller.scrollHeight - prevHeight
      scroller.scrollTop = prevTop + delta
      return
    }
    if (shouldCenterAnchorRef.current && !loading && anchorRowRef.current) {
      shouldCenterAnchorRef.current = false
      anchorRowRef.current.scrollIntoView({ block: 'center' })
    }
  }, [lines, loading])

  const scrollToAnchor = () => {
    anchorRowRef.current?.scrollIntoView({ behavior: 'smooth', block: 'center' })
  }

  const loadOlder = async (step: number) => {
    if (loadingBefore || lines.length === 0) return
    const reqKey = activeFetchKeyRef.current
    const first = lines[0]
    setLoadingBefore(true)
    try {
      const res = await queryLogContext(
        { cluster: target.cluster },
        {
          namespace: target.entry.namespace,
          pod: target.entry.pod,
          container: target.entry.container || undefined,
          stream: streamFilter === 'all' ? undefined : streamFilter,
          anchor_ts: first.timestamp,
          before: step,
          after: 0,
          cursor_dir: 'before',
          skip_at_cursor: nextSkipBefore,
        },
      )

      if (activeFetchKeyRef.current !== reqKey) return
      const older = toUnifiedLines(res.entries ?? [], 'older')
      if (older.length > 0 && scrollContainerRef.current) {
        pendingScrollRestoreRef.current = {
          prevHeight: scrollContainerRef.current.scrollHeight,
          prevTop: scrollContainerRef.current.scrollTop,
        }
        setLines((prev) => [...older, ...prev])
        setAnchorIndex((prev) => (prev >= 0 ? prev + older.length : prev))
        setNextSkipBefore(res.next_skip_before ?? 0)
      }
      setHasMoreBefore(Boolean(res.has_more_before) && older.length > 0)
    } catch (err) {
      if (activeFetchKeyRef.current === reqKey) {
        message.error(`加载更早上下文失败：${err instanceof Error ? err.message : String(err)}`)
      }
    } finally {
      if (activeFetchKeyRef.current === reqKey) {
        setLoadingBefore(false)
      }
    }
  }

  const loadNewer = async (step: number) => {
    if (loadingAfter || lines.length === 0) return
    const reqKey = activeFetchKeyRef.current
    const last = lines[lines.length - 1]
    setLoadingAfter(true)
    try {
      const res = await queryLogContext(
        { cluster: target.cluster },
        {
          namespace: target.entry.namespace,
          pod: target.entry.pod,
          container: target.entry.container || undefined,
          stream: streamFilter === 'all' ? undefined : streamFilter,
          anchor_ts: last.timestamp,
          before: 0,
          after: step,
          cursor_dir: 'after',
          skip_at_cursor: nextSkipAfter,
        },
      )

      if (activeFetchKeyRef.current !== reqKey) return
      const newer = toUnifiedLines(res.entries ?? [], 'newer')
      if (newer.length > 0) {
        setLines((prev) => [...prev, ...newer])
        setNextSkipAfter(res.next_skip_after ?? 0)
      }
      setHasMoreAfter(Boolean(res.has_more_after) && newer.length > 0)
    } catch (err) {
      if (activeFetchKeyRef.current === reqKey) {
        message.error(`加载更新上下文失败：${err instanceof Error ? err.message : String(err)}`)
      }
    } finally {
      if (activeFetchKeyRef.current === reqKey) {
        setLoadingAfter(false)
      }
    }
  }

  const combinedMatchers = useMemo(() => {
    const trimmed = localSearch.trim()
    if (!trimmed) return mainMatchers
    const localExpr = stagesToExpr([createEmptyStage([createTermItem(trimmed)])], false)
    const localM = extractHighlightMatchers(localExpr).map((m) => ({
      ...m,
      stageIndex: 1, // Amber highlight for local panel search
    }))
    return [...mainMatchers, ...localM]
  }, [localSearch, mainMatchers])

  const localMatchCount = useMemo(() => {
    const q = localSearch.trim().toLowerCase()
    if (!q) return 0
    return lines.reduce((acc, l) => (l.message.toLowerCase().includes(q) ? acc + 1 : acc), 0)
  }, [lines, localSearch])

  const copyAllContext = async () => {
    const text = lines
      .map((l, idx) => {
        const prefix = idx === anchorIndex ? '>> ' : '   '
        return `${prefix}${dayjs(l.timestamp).format('YYYY-MM-DD HH:mm:ss.SSS')} [${l.stream || '-'}] ${l.message}`
      })
      .join('\n')
    const ok = await copyTextToClipboard(text)
    if (ok) {
      message.success(`已复制 ${lines.length} 行上下文日志`)
    } else {
      message.error('复制失败，请检查剪贴板权限')
    }
  }

  const titlePrimary = `${target.entry.namespace} / ${target.entry.pod}`
  const titleSub = target.entry.container || 'default'

  return (
    <div
      data-cds={embedded ? undefined : 'SplitInspector'}
      style={{
        display: 'flex',
        flexDirection: 'column',
        height: '100%',
        minHeight: embedded ? 0 : 420,
        background: 'var(--cds-surface-2)',
        borderRadius: embedded ? undefined : 'var(--cds-panel-radius)',
        boxShadow: embedded ? undefined : 'var(--cds-panel-shadow)',
        overflow: 'hidden',
      }}
    >
      {/* 顶部控制头 */}
      <div
        style={{
          padding: '10px 12px',
          borderBottom: '1px solid var(--cds-border-subtle)',
          display: 'flex',
          flexDirection: 'column',
          gap: 8,
          background: 'var(--cds-surface-2)',
          flex: 'none',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
          <div style={{ minWidth: 0, flex: 1 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
              <span
                style={{
                  padding: '1px 6px',
                  borderRadius: 4,
                  fontSize: 11,
                  fontWeight: 600,
                  background: 'var(--cds-tint-interact)',
                  color: 'var(--cds-interact-text)',
                  flex: 'none',
                }}
              >
                上下文检视
              </span>
              <span
                style={{
                  fontFamily: "'JetBrains Mono', monospace",
                  fontSize: 12,
                  fontWeight: 600,
                  color: 'var(--cds-text-primary)',
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
                title={titlePrimary}
              >
                {titlePrimary}
              </span>
            </div>
            <div
              className="tabular-nums"
              style={{
                fontSize: 11,
                color: 'var(--cds-text-muted)',
                marginTop: 2,
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
              title={titleSub}
            >
              流：{titleSub} · 锚点时刻 {dayjs(target.entry.timestamp).format('MM-DD HH:mm:ss.SSS')} · 已加载{' '}
              {lines.length} 行
            </div>
          </div>

          <div style={{ display: 'flex', alignItems: 'center', gap: 4, flex: 'none' }}>
            <SimpleTooltip title="滚动回到锚点命中行">
              <CdsButton
                variant="ghost"
                size="xs"
                aria-label="定位锚点行"
                icon={<Crosshair size={14} aria-hidden="true" />}
                onClick={scrollToAnchor}
                style={ICON_BTN_STYLE}
              />
            </SimpleTooltip>
            <SimpleTooltip title={wrap ? '当前自动换行（点击切换单行横向滚动）' : '当前单行展示（点击切换自动换行）'}>
              <CdsButton
                variant="ghost"
                size="xs"
                onClick={() => setWrap((w) => !w)}
                style={{ fontSize: 11, paddingInline: 6 }}
              >
                {wrap ? '换行' : '单行'}
              </CdsButton>
            </SimpleTooltip>
            <SimpleTooltip title="复制当前已加载的全部上下文">
              <CdsButton
                variant="ghost"
                size="xs"
                aria-label="复制上下文日志"
                icon={<Copy size={14} aria-hidden="true" />}
                onClick={copyAllContext}
                style={ICON_BTN_STYLE}
              />
            </SimpleTooltip>
            {!embedded && (
              <>
                <SimpleTooltip title={maximized ? '恢复左右分栏视图' : '全宽展开上下文检视面板'}>
                  <CdsButton
                    variant="ghost"
                    size="xs"
                    aria-label={maximized ? '恢复分栏视图' : '最大化上下文面板'}
                    icon={maximized ? <Minimize2 size={14} aria-hidden="true" /> : <Maximize2 size={14} aria-hidden="true" />}
                    onClick={onToggleMaximized}
                    style={ICON_BTN_STYLE}
                  />
                </SimpleTooltip>
                <SimpleTooltip title="关闭上下文检视面板">
                  <CdsButton
                    variant="ghost"
                    size="xs"
                    aria-label="关闭上下文面板"
                    icon={<X size={14} aria-hidden="true" />}
                    onClick={onClose}
                    style={ICON_BTN_STYLE}
                  />
                </SimpleTooltip>
              </>
            )}
          </div>
        </div>

        {/* 二级检索与流过滤栏 */}
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          <SegmentedControl<'all' | 'stdout' | 'stderr'>
            size="sm"
            layoutId="ctx-panel-stream"
            value={streamFilter}
            onChange={(v) => setStreamFilter(v)}
            options={[
              { value: 'all', label: '全部流' },
              { value: 'stdout', label: 'stdout' },
              { value: 'stderr', label: 'stderr' },
            ]}
          />

          <Input
            size="sm"
            allowClear
            prefix={<Search size={14} aria-hidden="true" style={{ color: 'var(--cds-text-muted)' }} />}
            placeholder="在当前上下文中查找高亮…"
            aria-label="在当前上下文中查找高亮"
            value={localSearch}
            onChange={(e) => setLocalSearch(e.target.value)}
            onClear={() => setLocalSearch('')}
            className="min-w-[150px] flex-1"
          />

          {localSearch.trim() && (
            <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              命中 {localMatchCount} 行
            </span>
          )}
        </div>
      </div>

      {/* 主体日志滚动区（按时间正序从早到晚排列，符合自然阅读与堆栈追踪直觉） */}
      <div
        ref={scrollContainerRef}
        className="cds-scroll-mask-y"
        style={{
          flex: 1,
          overflowY: 'auto',
          overflowX: wrap ? 'hidden' : 'auto',
          background: 'var(--cds-surface-0)',
        }}
      >
        {loading ? (
          <div style={{ padding: 48, textAlign: 'center' }}>
            <Spinner size={20} />
            <div style={{ marginTop: 8, fontSize: 12, color: 'var(--cds-text-muted)' }}>
              正在拉取锚点前后精确上下文…
            </div>
          </div>
        ) : error ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error" showIcon title="拉取日志上下文失败" description={error} />
          </div>
        ) : lines.length === 0 ? (
          <div style={{ padding: 40, textAlign: 'center', color: 'var(--cds-text-muted)', fontSize: 12 }}>
            该时间点附近未找到上下文日志（可能对应流无输出或已超出存储保留期）
          </div>
        ) : (
          <>
            {/* 向上加载更早日志 */}
            <div
              style={{
                padding: '6px 12px',
                borderBottom: '1px solid var(--cds-border-subtle)',
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                gap: 8,
                background: 'var(--cds-surface-1)',
              }}
            >
              {hasMoreBefore ? (
                <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                  <CdsButton
                    size="xs"
                    variant="ghost"
                    loading={loadingBefore}
                    icon={<ArrowUp size={14} aria-hidden="true" />}
                    onClick={() => void loadOlder(20)}
                    style={{ fontSize: 12, color: 'var(--cds-interact)' }}
                  >
                    加载更早 20 行
                  </CdsButton>
                  <CdsButton
                    size="xs"
                    variant="ghost"
                    loading={loadingBefore}
                    onClick={() => void loadOlder(50)}
                    style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}
                  >
                    +50 行
                  </CdsButton>
                </div>
              ) : (
                <span style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
                  已到达最早可用日志边界
                </span>
              )}
            </div>

            {/* 逐行日志渲染 */}
            {lines.map((line, idx) => {
              const isAnchor = idx === anchorIndex
              const relOffset = anchorIndex >= 0 ? idx - anchorIndex : idx
              const level = parseLogLevel(line.message)
              const matchesLocal =
                localSearch.trim().length > 0 &&
                line.message.toLowerCase().includes(localSearch.trim().toLowerCase())

              return (
                <div
                  key={line.id}
                  ref={isAnchor ? anchorRowRef : undefined}
                  style={{
                    display: 'flex',
                    alignItems: 'flex-start',
                    gap: 8,
                    padding: '4px 12px',
                    borderBottom: '1px solid var(--cds-border-subtle)',
                    background: isAnchor
                      ? 'var(--cds-tint-interact)'
                      : matchesLocal
                        ? 'var(--cds-tint-warning)'
                        : 'transparent',
                    boxShadow: isAnchor ? 'inset 3px 0 0 var(--cds-interact)' : undefined,
                  }}
                >
                  {/* 相对锚点偏移列 */}
                  <span
                    className="tabular-nums"
                    style={{
                      flex: 'none',
                      width: 42,
                      textAlign: 'right',
                      fontSize: 11,
                      lineHeight: '20px',
                      fontFamily: "'JetBrains Mono', monospace",
                      fontWeight: isAnchor ? 600 : 400,
                      color: isAnchor ? 'var(--cds-interact-text)' : 'var(--cds-text-muted)',
                      userSelect: 'none',
                    }}
                  >
                    {isAnchor ? '锚点' : relOffset > 0 ? `+${relOffset}` : String(relOffset)}
                  </span>

                  {/* 毫秒时间戳 */}
                  <span
                    className="tabular-nums"
                    style={{
                      flex: 'none',
                      fontSize: 11,
                      lineHeight: '20px',
                      fontFamily: "'JetBrains Mono', monospace",
                      color: isAnchor ? 'var(--cds-text-secondary)' : 'var(--cds-text-muted)',
                      whiteSpace: 'nowrap',
                    }}
                  >
                    {dayjs(line.timestamp).format('HH:mm:ss.SSS')}
                  </span>

                  {/* stderr 标识（仅 stderr 时低调提示） */}
                  {line.stream === 'stderr' && (
                    <span
                      style={{
                        flex: 'none',
                        fontSize: 11,
                        lineHeight: '18px',
                        padding: '0 4px',
                        marginTop: 1,
                        borderRadius: 3,
                        fontFamily: "'JetBrains Mono', monospace",
                        background: 'var(--cds-tint-error)',
                        color: 'var(--cds-error)',
                      }}
                    >
                      err
                    </span>
                  )}

                  {levelMark(level)}

                  {/* 日志正文 */}
                  <span
                    style={{
                      flex: 1,
                      minWidth: 0,
                      fontFamily: "'JetBrains Mono', monospace",
                      fontSize: 12,
                      lineHeight: 1.65,
                      color: level === 'error' ? errorColor : 'var(--cds-text-primary)',
                      fontWeight: isAnchor ? 500 : 400,
                      whiteSpace: wrap ? 'pre-wrap' : 'pre',
                      wordBreak: wrap ? 'break-word' : 'normal',
                    }}
                  >
                    {highlightExpr(line.message, combinedMatchers)}
                  </span>
                </div>
              )
            })}

            {/* 向下加载更新日志 */}
            <div
              style={{
                padding: '6px 12px',
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                gap: 8,
                background: 'var(--cds-surface-1)',
              }}
            >
              {hasMoreAfter ? (
                <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                  <CdsButton
                    size="xs"
                    variant="ghost"
                    loading={loadingAfter}
                    icon={<ArrowDown size={14} aria-hidden="true" />}
                    onClick={() => void loadNewer(20)}
                    style={{ fontSize: 12, color: 'var(--cds-interact)' }}
                  >
                    加载更新 20 行
                  </CdsButton>
                  <CdsButton
                    size="xs"
                    variant="ghost"
                    loading={loadingAfter}
                    onClick={() => void loadNewer(50)}
                    style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}
                  >
                    +50 行
                  </CdsButton>
                </div>
              ) : (
                <span style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
                  已到达最新日志边界
                </span>
              )}
            </div>
          </>
        )}
      </div>
    </div>
  )
}
