// 统一日志探索器 —— 右侧日志详情检查器（Attributes / Context / JSON + 跨模块一键联动）
import { useMemo, useState, type CSSProperties } from 'react'
import { useNavigate } from 'react-router-dom'
import { Maximize2, Minimize2, X } from 'lucide-react'
import type { LogStatus, UnifiedLogEntry } from '../../api/logsTypes'
import {
  CdsButton,
  CdsMetaGrid,
  CodeBlock,
  CopyButton,
  SegmentedControl,
  StatusDot,
  WriteOnly,
} from '../../components/ui'
import type { CdsMetaItem, StatusDotKind } from '../../components/ui'
import { SimpleTooltip } from '../../components/ui/tooltip'
import type { extractHighlightMatchers } from '../../lib/keywordExpr'
import { useLogHighlight } from '../../lib/logHighlight'
import { LogContextPanel, type LogContextTarget } from './LogContextPanel'

export interface LogSideInspectorProps {
  entry: UnifiedLogEntry
  cluster: string
  pinnedColumns: string[]
  mainMatchers: ReturnType<typeof extractHighlightMatchers>
  maximized: boolean
  onToggleMaximized: () => void
  onClose: () => void
  onAddFilter: (key: string, value: string, negated?: boolean) => void
  onToggleColumn: (colKey: string) => void
}

type InspectorTab = 'attributes' | 'context' | 'json'

const ICON_BTN_STYLE: CSSProperties = { width: 'var(--cds-h-control--xs)', paddingInline: 0 }

interface AttrRow {
  label: string
  filterKey: string
  colKey: string
  value: string
  isCustom?: boolean
}

const STATUS_BADGE: Record<LogStatus, { kind: StatusDotKind; color: string; bg: string }> = {
  error: { kind: 'error', color: 'var(--cds-error)', bg: 'var(--cds-tint-error)' },
  warn: { kind: 'warning', color: 'var(--cds-warning)', bg: 'var(--cds-tint-warning)' },
  info: { kind: 'running', color: 'var(--cds-info)', bg: 'var(--cds-tint-info)' },
  debug: { kind: 'muted', color: 'var(--cds-text-tertiary)', bg: 'var(--cds-alpha-1)' },
  ok: { kind: 'ready', color: 'var(--cds-success)', bg: 'var(--cds-tint-success)' },
}

function buildAiDiagnosisPrompt(entry: UnifiedLogEntry): string {
  const scopeLine = `命名空间=${entry.namespace || '-'} Pod=${entry.pod || '-'} 容器=${entry.container || '-'}`
  const snippet = entry.message.length > 1500 ? `${entry.message.slice(0, 1500)}...` : entry.message
  const tracePart = entry.trace_id ? `\nTraceID: ${entry.trace_id}` : ''
  return `请分析以下异常日志的根因与排查建议：\n时间: ${entry.timestamp}\n状态: ${entry.status}\n来源: ${entry.source} (${scopeLine})${tracePart}\n日志正文:\n${snippet}`
}

export function LogSideInspector({
  entry,
  cluster,
  pinnedColumns,
  mainMatchers,
  maximized,
  onToggleMaximized,
  onClose,
  onAddFilter,
  onToggleColumn,
}: LogSideInspectorProps) {
  const navigate = useNavigate()
  const { highlightExpr } = useLogHighlight()
  const [activeTab, setActiveTab] = useState<InspectorTab>('attributes')
  const [hoveredRowKey, setHoveredRowKey] = useState<string | null>(null)

  const st = STATUS_BADGE[entry.status] ?? STATUS_BADGE.info

  const coreMetaItems = useMemo<CdsMetaItem[]>(
    () => [
      { key: 'timestamp', label: '时间戳', value: entry.timestamp || '—', copyText: entry.timestamp || undefined, mono: true, span: 2 },
      { key: 'status', label: '状态', value: entry.status.toUpperCase(), mono: true },
      { key: 'source', label: '来源', value: entry.source, mono: true },
      { key: 'service', label: '服务', value: entry.service || '—', copyText: entry.service || undefined, mono: true },
      { key: 'target', label: '目标实例 / Pod', value: entry.target || entry.host || '—', copyText: entry.target || entry.host || undefined, mono: true },
    ],
    [entry],
  )

  const attrRows = useMemo<AttrRow[]>(() => {
    const coreCandidates: AttrRow[] = [
      { label: 'service', filterKey: 'service', colKey: 'service', value: entry.service },
      { label: 'host', filterKey: 'host', colKey: 'host', value: entry.host },
      { label: 'namespace', filterKey: 'ns', colKey: 'namespace', value: entry.namespace },
      { label: 'pod', filterKey: 'pod', colKey: 'pod', value: entry.pod },
      { label: 'container', filterKey: 'container', colKey: 'container', value: entry.container },
      { label: 'stream', filterKey: 'stream', colKey: 'stream', value: entry.stream },
      { label: 'trace_id', filterKey: 'trace_id', colKey: 'trace_id', value: entry.trace_id ?? '' },
    ]
    const base = coreCandidates.filter((item) => Boolean(item.value))
    const fieldEntries = Object.entries(entry.fields ?? {})
      .filter(([, v]) => v !== undefined && v !== '')
      .toSorted(([a], [b]) => a.localeCompare(b))
    for (const [k, v] of fieldEntries) {
      const attrKey = k.startsWith('@') ? k : `@${k}`
      base.push({
        label: attrKey,
        filterKey: attrKey,
        colKey: attrKey,
        value: v,
        isCustom: true,
      })
    }
    return base
  }, [entry])

  const contextTarget = useMemo<LogContextTarget>(
    () => ({
      cluster,
      entry: {
        timestamp: entry.timestamp,
        namespace: entry.namespace,
        pod: entry.pod,
        app: entry.service,
        container: entry.container,
        node: entry.host,
        stream: entry.stream,
        message: entry.message,
      },
    }),
    [cluster, entry],
  )

  const formattedJson = useMemo(() => JSON.stringify(entry, null, 2), [entry])

  return (
    <div
      data-cds="SplitInspector"
      style={{
        display: 'flex',
        flexDirection: 'column',
        height: '100%',
        minHeight: 0,
        background: 'var(--cds-surface-2)',
        overflow: 'hidden',
      }}
    >
      {/* 顶部摘要 + 跨模块联动跳转 + 最大化/关闭 */}
      <div
        style={{
          padding: '10px 14px',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          display: 'flex',
          flexDirection: 'column',
          gap: 10,
          background: 'var(--cds-surface-2)',
          flexShrink: 0,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0, flex: 1 }}>
            <StatusDot kind={st.kind} pulse={false} />
            <span
              style={{
                fontSize: 11,
                fontWeight: 600,
                fontFamily: 'var(--font-anthropic-mono)',
                padding: '1px 6px',
                borderRadius: 'var(--radius-sm)',
                background: st.bg,
                color: st.color,
                flexShrink: 0,
              }}
            >
              {entry.status.toUpperCase()}
            </span>
            <span
              title={entry.service || entry.target || entry.source}
              style={{
                fontSize: 13,
                fontWeight: 600,
                color: 'var(--cds-text-primary)',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {entry.service || entry.target || entry.source}
            </span>
          </div>

          <div style={{ display: 'flex', alignItems: 'center', gap: 4, flexShrink: 0 }}>
            <SimpleTooltip title={maximized ? '恢复左右分栏视图' : '全宽展开日志详情'}>
              <CdsButton
                variant="ghost"
                size="xs"
                aria-label={maximized ? '恢复分栏视图' : '最大化日志详情'}
                icon={maximized ? <Minimize2 size={14} aria-hidden="true" /> : <Maximize2 size={14} aria-hidden="true" />}
                onClick={onToggleMaximized}
                style={ICON_BTN_STYLE}
              />
            </SimpleTooltip>
            <CdsButton
              variant="ghost"
              size="xs"
              aria-label="关闭日志详情"
              icon={<X size={14} aria-hidden="true" />}
              onClick={onClose}
              style={ICON_BTN_STYLE}
            />
          </div>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' }}>
          <SegmentedControl<InspectorTab>
            size="sm"
            value={activeTab}
            onChange={setActiveTab}
            options={[
              { value: 'attributes', label: 'Attributes' },
              { value: 'context', label: 'Context' },
              { value: 'json', label: 'JSON' },
            ]}
          />

          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            {entry.trace_id && (
              <CdsButton
                variant="tinted"
                size="xs"
                onClick={() => navigate(`/apm/traces?trace_id=${encodeURIComponent(entry.trace_id!)}`)}
              >
                Trace 链路
              </CdsButton>
            )}
            {entry.namespace && entry.pod && (
              <CdsButton
                variant="secondary"
                size="xs"
                onClick={() =>
                  navigate(`/workloads/pod/${encodeURIComponent(entry.namespace)}/${encodeURIComponent(entry.pod)}`)
                }
              >
                Pod 详情
              </CdsButton>
            )}
            <WriteOnly>
              <CdsButton
                variant="brand"
                size="xs"
                onClick={() =>
                  navigate(`/ai-assistant?new=1&prompt=${encodeURIComponent(buildAiDiagnosisPrompt(entry))}`)
                }
              >
                AI 诊断
              </CdsButton>
            </WriteOnly>
          </div>
        </div>
      </div>

      {/* 主体 Tab 内容区 */}
      {activeTab === 'context' ? (
        <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
          <LogContextPanel
            target={contextTarget}
            mainMatchers={mainMatchers}
            maximized={maximized}
            onToggleMaximized={onToggleMaximized}
            onClose={onClose}
            embedded
          />
        </div>
      ) : activeTab === 'json' ? (
        <div className="cds-scroll-mask-y" style={{ flex: 1, minHeight: 0, overflowY: 'auto', padding: '8px 14px 14px' }}>
          <CodeBlock code={formattedJson} language="json" />
        </div>
      ) : (
        <div
          className="cds-scroll-mask-y"
          style={{
            flex: 1,
            minHeight: 0,
            overflowY: 'auto',
            padding: 14,
            display: 'flex',
            flexDirection: 'column',
            gap: 14,
          }}
        >
          {/* 原始消息正文内凹沙盒 */}
          <div className="cds-copy-area">
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                marginBottom: 6,
              }}
            >
              <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)' }}>
                日志正文 (Message)
              </span>
              <CopyButton text={entry.message} size="xxs" iconOnly revealOnHover title="复制日志正文" />
            </div>
            <pre
              className="logs-json-sandbox overflow-wrap-anywhere"
              style={{ whiteSpace: 'pre-wrap', lineHeight: 1.6 }}
            >
              {highlightExpr(entry.message, mainMatchers)}
            </pre>
          </div>

          <CdsMetaGrid items={coreMetaItems} columns={2} size="sm" />

          {/* 结构化属性交互行：支持 += / -= / 设为列 / 复制 */}
          <div>
            <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)', marginBottom: 6 }}>
              事件属性 ({attrRows.length})
            </div>
            <div
              style={{
                background: 'var(--cds-surface-3)',
                borderRadius: 'var(--cds-radius)',
                overflow: 'hidden',
              }}
            >
              {attrRows.map((row) => {
                const isPinned =
                  pinnedColumns.includes(row.colKey) || pinnedColumns.includes(row.filterKey)
                const isHovered = hoveredRowKey === row.label
                return (
                  <div
                    key={row.label}
                    className="cds-copy-trigger"
                    onMouseEnter={() => setHoveredRowKey(row.label)}
                    onMouseLeave={() => setHoveredRowKey((prev) => (prev === row.label ? null : prev))}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      justifyContent: 'space-between',
                      gap: 8,
                      padding: '6px 10px',
                      borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
                      background: isHovered ? 'var(--cds-surface-4)' : 'transparent',
                      transition: 'background-color var(--cds-dur-fast) var(--cds-ease-swift)',
                    }}
                  >
                    <div style={{ display: 'flex', alignItems: 'baseline', gap: 8, minWidth: 0, flex: 1 }}>
                      <span
                        style={{
                          flex: 'none',
                          width: 112,
                          fontSize: 12,
                          fontFamily: 'var(--font-anthropic-mono)',
                          color: row.isCustom ? 'var(--cds-interact-text)' : 'var(--cds-text-tertiary)',
                          overflow: 'hidden',
                          textOverflow: 'ellipsis',
                          whiteSpace: 'nowrap',
                        }}
                        title={row.label}
                      >
                        {row.label}
                      </span>
                      <span
                        className="overflow-wrap-anywhere tabular-nums"
                        style={{
                          flex: 1,
                          minWidth: 0,
                          fontSize: 12,
                          fontFamily: 'var(--font-anthropic-mono)',
                          color: 'var(--cds-text-primary)',
                        }}
                      >
                        {row.value}
                      </span>
                    </div>

                    <div
                      style={{
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: 4,
                        flexShrink: 0,
                        opacity: isHovered || isPinned ? 1 : 0.45,
                        transition: 'opacity var(--cds-dur-fast) var(--cds-ease-swift)',
                      }}
                    >
                      <SimpleTooltip title={`过滤 ${row.filterKey}:${row.value}`}>
                        <button
                          type="button"
                          onClick={() => onAddFilter(row.filterKey, row.value, false)}
                          style={{
                            height: 20,
                            padding: '0 6px',
                            border: 'none',
                            borderRadius: 'var(--radius-sm)',
                            background: 'var(--cds-alpha-2)',
                            color: 'var(--cds-text-primary)',
                            fontFamily: 'var(--font-anthropic-mono)',
                            fontSize: 11,
                            cursor: 'pointer',
                          }}
                        >
                          +=
                        </button>
                      </SimpleTooltip>
                      <SimpleTooltip title={`排除 -${row.filterKey}:${row.value}`}>
                        <button
                          type="button"
                          onClick={() => onAddFilter(row.filterKey, row.value, true)}
                          style={{
                            height: 20,
                            padding: '0 6px',
                            border: 'none',
                            borderRadius: 'var(--radius-sm)',
                            background: 'var(--cds-alpha-2)',
                            color: 'var(--cds-text-secondary)',
                            fontFamily: 'var(--font-anthropic-mono)',
                            fontSize: 11,
                            cursor: 'pointer',
                          }}
                        >
                          -=
                        </button>
                      </SimpleTooltip>
                      <SimpleTooltip title={isPinned ? '从表格列移除' : '设为表格展示列'}>
                        <button
                          type="button"
                          onClick={() => onToggleColumn(row.colKey)}
                          style={{
                            height: 20,
                            padding: '0 6px',
                            border: 'none',
                            borderRadius: 'var(--radius-sm)',
                            background: isPinned ? 'var(--cds-tint-interact)' : 'var(--cds-alpha-2)',
                            color: isPinned ? 'var(--cds-interact-text)' : 'var(--cds-text-secondary)',
                            fontSize: 11,
                            cursor: 'pointer',
                          }}
                        >
                          {isPinned ? '已设列' : '设为列'}
                        </button>
                      </SimpleTooltip>
                      <CopyButton text={row.value} size="xxs" iconOnly revealOnHover />
                    </div>
                  </div>
                )
              })}
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
