// 右侧检视栏分体卡片组（对齐 Claude 原版分卡设计 —— Open Claude UI / CDS 2.0）：
// - 每个有数据的模块渲染为独立的 Surface 2 + --cds-panel-shadow 圆角卡片，卡片间留有 10px 呼吸间距
// - 无数据的模块自动隐藏，不渲染空手风琴占位框；仅在用户于空会话手动点开检视栏时展示轻量空态提示卡
// - 遵循单闭合边框铁律（1-Border Rule）与去彩色单色阶梯：实心单色完成圆勾 + 删除线、Surface 3 无框连接器图标块
import { useState } from 'react'
import type { ReactNode } from 'react'
import { PulseRunningDot, Spinner, truncateFileName } from '../ui'
import { fmtSize, formatDateTime, formatTimeWithSeconds } from '../../lib/format'
import { collectEditedPaths, normalizeWorkspacePath } from '../../lib/aiInspectorModel'
import type { ConnectorIconKind, SessionConnectorItem } from '../../lib/aiInspectorModel'
import type { TodoItem } from '../../api/ai'

// eslint-disable-next-line react-refresh/only-export-components
export { collectEditedPaths, normalizeWorkspacePath }
export type { ConnectorIconKind, SessionConnectorItem }

const MONO = 'var(--cds-font-mono)'

/** 时间线上的工具（字段取自 AiAssistant 的 ToolItem 子集） */
export interface PanelTool {
  id: string
  name: string
  input: unknown
  status: 'running' | 'done' | 'error' | 'denied'
  parentId?: string | null
  description?: string
  subagentType?: string
}

/** 会话累积的输入/读取/@引用条目 */
export interface PanelRef {
  path: string
  kind: '附件' | '读取' | '引用'
  /** 是否在当前会话工作区内（可点击预览）；系统外部路径如 /etc/my.cnf 或 @资源引用不可直接作为工作区文件打开 */
  clickable?: boolean
}

/** 会话产出的文件条目（产物数据源） */
export interface OutputFileItem {
  path: string
  size?: number
  mtime?: string | number
  streaming?: boolean
  lineCount?: number
  isLatest?: boolean
}

export interface PanelData {
  todos: TodoItem[]
  /** 最新一轮工具轨迹（供单文件预览态顶部实时状态胶囊感知后台运行中工具） */
  timeline: PanelTool[]
  streaming: boolean
  /** 本会话产出的文件列表（合并 Write/Edit 工具产出与会话落盘文件） */
  outputs: OutputFileItem[]
  /** 本会话调用的工具与 MCP 连接器聚合列表 */
  connectors: SessionConnectorItem[]
  /** 输入附件、读取文件与显式 @引用 */
  refs: PanelRef[]
}

// ===== 独立圆角细描边卡片外壳（Surface 2 + --cds-panel-shadow，内部零分割线、零嵌套边框） =====
function InspectorCard({
  title,
  extra,
  children,
}: {
  title: string
  extra?: ReactNode
  children: ReactNode
}) {
  return (
    <section
      data-cds="Card"
      style={{
        background: 'var(--cds-surface-2)',
        borderRadius: 12,
        padding: '14px 16px',
        boxShadow: 'var(--cds-panel-shadow)',
      }}
    >
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 8,
          marginBottom: 12,
        }}
      >
        <span
          style={{
            fontSize: 13,
            lineHeight: '18px',
            fontWeight: 'var(--cds-wght-semibold, 580)',
            color: 'var(--cds-text-primary)',
          }}
        >
          {title}
        </span>
        {extra}
      </div>
      {children}
    </section>
  )
}

// ===== 1. 进度卡片（实心单色完成圆勾 + 已完成删除线，无竖向连接线） =====
function StepCompletedCircle() {
  return (
    <svg
      width="16"
      height="16"
      viewBox="0 0 16 16"
      fill="none"
      aria-hidden="true"
      style={{ flexShrink: 0, marginTop: 1, display: 'block' }}
    >
      <circle cx="8" cy="8" r="7.25" fill="var(--cds-text-secondary)" />
      <path
        d="M5 8.15L7.05 10.2L11.15 5.85"
        stroke="var(--cds-surface-2)"
        strokeWidth="1.6"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  )
}

function StepPendingCircle() {
  return (
    <svg
      width="16"
      height="16"
      viewBox="0 0 16 16"
      fill="none"
      aria-hidden="true"
      style={{ flexShrink: 0, marginTop: 1, display: 'block' }}
    >
      <circle
        cx="8"
        cy="8"
        r="6.6"
        stroke="var(--cds-text-muted)"
        strokeOpacity="0.55"
        strokeWidth="1.3"
      />
    </svg>
  )
}

function ProgressCard({ todos, streaming }: { todos: TodoItem[]; streaming: boolean }) {
  return (
    <InspectorCard title="进度">
      <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
        {todos.map((t, i) => {
          const isCompleted = t.status === 'completed'
          const isRunning = t.status === 'in_progress' && streaming
          const isUnfinished = t.status === 'in_progress' && !streaming
          return (
            <div
              key={`${i}|${t.content}`}
              style={{
                display: 'flex',
                alignItems: 'flex-start',
                gap: 10,
              }}
            >
              {isCompleted ? (
                <StepCompletedCircle />
              ) : isRunning ? (
                <span
                  style={{
                    width: 16,
                    height: 16,
                    marginTop: 1,
                    flexShrink: 0,
                    display: 'inline-flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                  }}
                >
                  <Spinner size={13} />
                </span>
              ) : (
                <StepPendingCircle />
              )}

              <div style={{ flex: 1, minWidth: 0 }}>
                <span
                  style={{
                    fontSize: 13,
                    lineHeight: '18px',
                    fontWeight: isRunning ? 'var(--cds-wght-medium, 500)' : 400,
                    color: isRunning
                      ? 'var(--cds-text-primary)'
                      : isCompleted
                        ? 'var(--cds-text-tertiary)'
                        : 'var(--cds-text-secondary)',
                    textDecoration: isCompleted ? 'line-through' : 'none',
                    textDecorationColor: isCompleted ? 'var(--cds-text-muted)' : undefined,
                  }}
                >
                  {isRunning ? t.activeForm || t.content : t.content}
                </span>
                {isUnfinished && (
                  <span style={{ marginLeft: 6, fontSize: 11, color: 'var(--cds-text-muted)' }}>（未收尾）</span>
                )}
              </div>
            </div>
          )
        })}
      </div>
    </InspectorCard>
  )
}

// ===== 2. 产物卡片（仅在存在产出文件时渲染，Surface 3 单色图标块 + 点击预览/悬停下载） =====
const baseName = (p: string) => p.split('/').pop() ?? p

function fileTypeLabel(path: string): string {
  const name = baseName(path).toLowerCase()
  const ext = name.includes('.') ? name.slice(name.lastIndexOf('.') + 1) : ''
  if (ext === 'markdown') return 'MD'
  if (ext === 'yml') return 'YAML'
  if (ext === 'htm') return 'HTML'
  if (ext === 'ipynb') return 'JSON'
  if (ext === 'bash') return 'SH'
  if (['png', 'jpg', 'jpeg', 'gif', 'webp', 'svg'].includes(ext)) return 'IMG'
  return ext ? ext.slice(0, 4).toUpperCase() : 'FILE'
}

function OutputArtifactRow({
  item,
  onSelect,
  onDownload,
}: {
  item: OutputFileItem
  onSelect: () => void
  onDownload: () => void
}) {
  const [hovered, setHovered] = useState(false)
  const label = fileTypeLabel(item.path)
  const fileName = baseName(item.path)
  const dotIdx = fileName.lastIndexOf('.')
  const hasExt = dotIdx > 0 && dotIdx < fileName.length - 1 && fileName.length - dotIdx <= 10
  const stem = hasExt ? fileName.slice(0, dotIdx) : fileName
  const ext = hasExt ? fileName.slice(dotIdx) : ''
  const dirPrefix = item.path.includes('/') ? item.path.slice(0, item.path.lastIndexOf('/') + 1) : ''
  const metaParts: string[] = []
  if (dirPrefix) metaParts.push(dirPrefix)
  if (item.size != null && item.size > 0) metaParts.push(fmtSize(item.size))
  let fullTimeStr = ''
  if (item.mtime) {
    const iso =
      typeof item.mtime === 'number'
        ? new Date(item.mtime < 1e12 ? item.mtime * 1000 : item.mtime).toISOString()
        : item.mtime
    const t = formatTimeWithSeconds(iso)
    if (t && !t.includes('—') && t !== '-') metaParts.push(t)
    const dt = formatDateTime(iso)
    if (dt && dt !== '—') fullTimeStr = dt
  }
  const subtitle = item.streaming
    ? `正在写入${item.lineCount ? ` · ${item.lineCount} 行` : '...'}`
    : metaParts.length > 0
      ? metaParts.join(' · ')
      : ''

  return (
    <div
      className="ai-hover-host"
      onClick={onSelect}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      title={`点击预览 ${item.path}${fullTimeStr ? ` (${fullTimeStr})` : ''}`}
      style={{
        display: 'flex',
        alignItems: 'flex-start',
        gap: 10,
        margin: '0 -6px',
        padding: '6px 6px',
        borderRadius: 8,
        cursor: 'pointer',
        background: hovered ? 'var(--cds-alpha-1)' : 'transparent',
        transition: 'background-color var(--cds-dur-snap) ease',
      }}
    >
      <div
        style={{
          width: 28,
          height: 28,
          marginTop: 1,
          borderRadius: 6,
          background: 'var(--cds-surface-3)',
          color: 'var(--cds-text-secondary)',
          fontFamily: MONO,
          fontSize: 10,
          fontWeight: 600,
          letterSpacing: '0.02em',
          display: 'inline-flex',
          alignItems: 'center',
          justifyContent: 'center',
          flexShrink: 0,
        }}
      >
        {item.streaming ? <PulseRunningDot /> : label}
      </div>

      <div style={{ flex: 1, minWidth: 0 }}>
        <div
          style={{
            fontSize: 13,
            fontWeight: 'var(--cds-wght-medium, 500)',
            color: 'var(--cds-text-primary)',
            display: '-webkit-box',
            WebkitLineClamp: 2,
            WebkitBoxOrient: 'vertical',
            overflow: 'hidden',
            wordBreak: 'break-all',
            lineHeight: '17px',
          }}
        >
          <span>{stem}</span>
          {ext && <span style={{ color: 'var(--cds-text-tertiary)' }}>{ext}</span>}
        </div>
        {(subtitle || (item.isLatest && !item.streaming)) && (
          <div
            className="tabular-nums"
            style={{
              display: 'flex',
              alignItems: 'center',
              gap: 6,
              flexWrap: 'wrap',
              fontSize: 11,
              color: 'var(--cds-text-muted)',
              marginTop: 2,
              lineHeight: '16px',
            }}
          >
            {item.isLatest && !item.streaming && (
              <span
                style={{
                  padding: '0 6px',
                  borderRadius: 99,
                  fontSize: 11,
                  lineHeight: '16px',
                  fontWeight: 500,
                  background: 'var(--cds-tint-interact)',
                  color: 'var(--cds-interact-text)',
                  flexShrink: 0,
                }}
              >
                最新
              </span>
            )}
            {subtitle && (
              <span
                style={{
                  minWidth: 0,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
              >
                {subtitle}
              </span>
            )}
          </div>
        )}
      </div>

      {!item.streaming && (
        <button
          type="button"
          className="ai-hover-actions"
          title={`下载 ${baseName(item.path)}`}
          aria-label={`下载 ${baseName(item.path)}`}
          onClick={(e) => {
            e.stopPropagation()
            onDownload()
          }}
          style={{
            width: 24,
            height: 24,
            borderRadius: 6,
            border: 'none',
            background: hovered ? 'var(--cds-surface-3)' : 'transparent',
            color: hovered ? 'var(--cds-text-primary)' : 'var(--cds-text-tertiary)',
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            cursor: 'pointer',
            flexShrink: 0,
            transition: 'background-color var(--cds-dur-snap) ease, color var(--cds-dur-snap) ease',
          }}
        >
          <svg width="13" height="13" viewBox="0 0 14 14" fill="none" aria-hidden="true">
            <path
              d="M7 2.2V9.2M7 9.2L4.3 6.5M7 9.2L9.7 6.5M2.5 11.5H11.5"
              stroke="currentColor"
              strokeWidth="1.35"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
          </svg>
        </button>
      )}
    </div>
  )
}

function OutputsCard({
  outputs,
  onSelectFile,
  onDownloadFile,
}: {
  outputs: OutputFileItem[]
  onSelectFile: (p: string) => void
  onDownloadFile: (p: string) => void
}) {
  const hasStreaming = outputs.some((o) => o.streaming)
  return (
    <InspectorCard
      title="产物"
      extra={
        hasStreaming ? (
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
            <PulseRunningDot />
            <span>写入中</span>
          </span>
        ) : outputs.length > 1 ? (
          <span style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>最新在前</span>
        ) : undefined
      }
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
        {outputs.map((item) => (
          <OutputArtifactRow
            key={item.path}
            item={item}
            onSelect={() => onSelectFile(item.path)}
            onDownload={() => onDownloadFile(item.path)}
          />
        ))}
      </div>
    </InspectorCard>
  )
}

// ===== 3. 上下文卡片（连接器 + 引用与附件） =====
function ConnectorGlyph({ kind }: { kind: ConnectorIconKind }) {
  switch (kind) {
    case 'web':
      // 浏览器窗口 + 指针（1:1 对应 Claude 原版 Web search 线性图标）
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <rect x="2" y="2.5" width="12" height="10" rx="2" stroke="currentColor" strokeWidth="1.3" />
          <line x1="2" y1="5.5" x2="14" y2="5.5" stroke="currentColor" strokeWidth="1.2" />
          <path
            d="M8.8 8.2L10.3 12.2L11.2 10.5L12.9 9.7L8.8 8.2Z"
            stroke="currentColor"
            strokeWidth="1.15"
            strokeLinejoin="round"
          />
        </svg>
      )
    case 'k8s':
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <polygon
            points="8,1.8 13.4,4.9 13.4,11.1 8,14.2 2.6,11.1 2.6,4.9"
            stroke="currentColor"
            strokeWidth="1.3"
            strokeLinejoin="round"
          />
          <circle cx="8" cy="8" r="2" stroke="currentColor" strokeWidth="1.25" />
        </svg>
      )
    case 'logs':
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <rect x="2.2" y="2.5" width="11.6" height="11" rx="2" stroke="currentColor" strokeWidth="1.3" />
          <path d="M5 6H11M5 8.5H11M5 11H8.5" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
        </svg>
      )
    case 'metrics':
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <path
            d="M2.2 10.5L5.4 7.2L8.2 9.4L13.8 4.2"
            stroke="currentColor"
            strokeWidth="1.35"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
          <path d="M10.8 4.2H13.8V7.2" stroke="currentColor" strokeWidth="1.35" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      )
    case 'alerts':
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <path
            d="M8 2.5C5.8 2.5 4.2 4.2 4.2 6.5V9.6L2.8 11.2H13.2L11.8 9.6V6.5C11.8 4.2 10.2 2.5 8 2.5Z"
            stroke="currentColor"
            strokeWidth="1.3"
            strokeLinejoin="round"
          />
          <path d="M6.6 12.8C6.9 13.4 7.4 13.7 8 13.7C8.6 13.7 9.1 13.4 9.4 12.8" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
        </svg>
      )
    case 'terminal':
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <rect x="2" y="2.8" width="12" height="10.4" rx="2" stroke="currentColor" strokeWidth="1.3" />
          <path d="M4.8 6.2L7 8L4.8 9.8M8.2 10H11" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      )
    case 'search':
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <circle cx="7.2" cy="7.2" r="4.3" stroke="currentColor" strokeWidth="1.35" />
          <path d="M10.5 10.5L13.5 13.5" stroke="currentColor" strokeWidth="1.35" strokeLinecap="round" />
        </svg>
      )
    case 'skill':
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <path
            d="M3.2 3C3.2 2.45 3.65 2 4.2 2H12.2V12.5H4.4C3.74 12.5 3.2 13.04 3.2 13.7V3Z"
            stroke="currentColor"
            strokeWidth="1.3"
            strokeLinejoin="round"
          />
          <path d="M3.2 12.8C3.2 12.1 3.75 11.6 4.4 11.6H12.8V14H4.4C3.74 14 3.2 13.46 3.2 12.8Z" stroke="currentColor" strokeWidth="1.3" strokeLinejoin="round" />
        </svg>
      )
    case 'agent':
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <circle cx="5.2" cy="5.2" r="2.2" stroke="currentColor" strokeWidth="1.3" />
          <circle cx="11.2" cy="5.2" r="1.9" stroke="currentColor" strokeWidth="1.25" />
          <path d="M2.2 12.6C2.5 10.6 3.7 9.6 5.2 9.6C6.7 9.6 7.9 10.6 8.2 12.6" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
          <path d="M9.2 12.4C9.5 10.9 10.3 10.1 11.4 10.1C12.5 10.1 13.3 10.9 13.6 12.4" stroke="currentColor" strokeWidth="1.25" strokeLinecap="round" />
        </svg>
      )
    case 'diag':
    case 'connector':
    default:
      return (
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <path
            d="M2.2 8H5.1L6.7 4.2L9.2 11.8L10.9 8H13.8"
            stroke="currentColor"
            strokeWidth="1.35"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      )
  }
}

function ContextRefRow({
  item,
  onSelect,
}: {
  item: PanelRef
  onSelect?: () => void
}) {
  const [hovered, setHovered] = useState(false)
  const canClick = item.clickable !== false && !!onSelect
  const displayName = item.kind === '引用' ? item.path : baseName(item.path)
  const { head, ext } = truncateFileName(displayName, 24)

  return (
    <div
      onClick={canClick ? onSelect : undefined}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      title={canClick ? `点击预览 ${item.path}` : item.path}
      style={{
        display: 'flex',
        alignItems: 'center',
        gap: 10,
        margin: canClick ? '0 -6px' : 0,
        padding: canClick ? '4px 6px' : '2px 0',
        borderRadius: 7,
        cursor: canClick ? 'pointer' : 'default',
        background: hovered && canClick ? 'var(--cds-alpha-1)' : 'transparent',
        transition: 'background-color var(--cds-dur-snap) ease',
      }}
    >
      <span
        style={{
          width: 26,
          height: 26,
          borderRadius: 6,
          background: 'var(--cds-surface-3)',
          color: 'var(--cds-text-secondary)',
          display: 'inline-flex',
          alignItems: 'center',
          justifyContent: 'center',
          flexShrink: 0,
        }}
      >
        <svg width="13" height="13" viewBox="0 0 14 14" fill="none" aria-hidden="true">
          <path
            d="M8.25 1.75H3.75C3.2 1.75 2.75 2.2 2.75 2.75V11.25C2.75 11.8 3.2 12.25 3.75 12.25H10.25C10.8 12.25 11.25 11.8 11.25 11.25V4.75L8.25 1.75Z"
            stroke="currentColor"
            strokeWidth="1.2"
            strokeLinejoin="round"
          />
          <path d="M8 1.75V4.75H11.25" stroke="currentColor" strokeWidth="1.2" strokeLinejoin="round" />
        </svg>
      </span>
      <span
        style={{
          flex: 1,
          minWidth: 0,
          fontSize: 13,
          lineHeight: '18px',
          color: canClick ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
          overflow: 'hidden',
          textOverflow: 'ellipsis',
          whiteSpace: 'nowrap',
        }}
      >
        <span>{head}</span>
        {ext && <span style={{ color: 'var(--cds-text-tertiary)' }}>{ext}</span>}
      </span>
      <span style={{ fontSize: 11, color: 'var(--cds-text-muted)', flexShrink: 0 }}>{item.kind}</span>
    </div>
  )
}

function ContextCard({
  connectors,
  refs,
  onSelectFile,
}: {
  connectors: SessionConnectorItem[]
  refs: PanelRef[]
  onSelectFile: (p: string) => void
}) {
  return (
    <InspectorCard title="上下文">
      {connectors.length > 0 && (
        <div>
          <div
            style={{
              fontSize: 12,
              lineHeight: '16px',
              color: 'var(--cds-text-muted)',
              marginBottom: 8,
            }}
          >
            连接器
          </div>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
            {connectors.map((c) => (
              <div
                key={c.id}
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  gap: 10,
                }}
              >
                <span
                  style={{
                    width: 26,
                    height: 26,
                    borderRadius: 6,
                    background: 'var(--cds-surface-3)',
                    color: 'var(--cds-text-secondary)',
                    display: 'inline-flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                    flexShrink: 0,
                  }}
                >
                  <ConnectorGlyph kind={c.iconKind} />
                </span>
                <span
                  style={{
                    flex: 1,
                    minWidth: 0,
                    fontSize: 13,
                    lineHeight: '18px',
                    color: 'var(--cds-text-secondary)',
                    overflow: 'hidden',
                    textOverflow: 'ellipsis',
                    whiteSpace: 'nowrap',
                  }}
                >
                  {c.label}
                </span>
              </div>
            ))}
          </div>
        </div>
      )}

      {refs.length > 0 && (
        <div style={{ marginTop: connectors.length > 0 ? 12 : 0 }}>
          <div
            style={{
              fontSize: 12,
              lineHeight: '16px',
              color: 'var(--cds-text-muted)',
              marginBottom: 8,
            }}
          >
            引用与附件
          </div>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
            {refs.map((r) => (
              <ContextRefRow
                key={`${r.kind}:${r.path}`}
                item={r}
                onSelect={r.clickable !== false ? () => onSelectFile(r.path) : undefined}
              />
            ))}
          </div>
        </div>
      )}
    </InspectorCard>
  )
}

// ===== 分体卡片总成（按需渲染有数据的卡片；空会话手动展开时提供轻量空态） =====
export function PanelSections({
  data,
  onSelectFile,
  onDownloadFile,
  showEmptyFallback = false,
}: {
  data: PanelData
  onSelectFile: (p: string) => void
  onDownloadFile: (p: string) => void
  /** 当没有任何进度、产物、连接器或引用时，是否展示克制的空态提示卡（供手动展开或窄屏抽屉使用） */
  showEmptyFallback?: boolean
}) {
  const hasProgress = data.todos.length > 0
  const hasOutputs = data.outputs.length > 0
  const hasContext = data.connectors.length > 0 || data.refs.length > 0

  if (!hasProgress && !hasOutputs && !hasContext) {
    if (!showEmptyFallback) return null
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
        <InspectorCard title="进度">
          <div style={{ fontSize: 12, lineHeight: '18px', color: 'var(--cds-text-muted)' }}>
            多步诊断任务的步骤清单将显示在此处。
          </div>
        </InspectorCard>
        <InspectorCard title="上下文">
          <div style={{ fontSize: 12, lineHeight: '18px', color: 'var(--cds-text-muted)' }}>
            会话调用的连接器与引用文件将显示在此处。
          </div>
        </InspectorCard>
      </div>
    )
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
      {hasProgress && <ProgressCard todos={data.todos} streaming={data.streaming} />}
      {hasOutputs && (
        <OutputsCard
          outputs={data.outputs}
          onSelectFile={onSelectFile}
          onDownloadFile={onDownloadFile}
        />
      )}
      {hasContext && (
        <ContextCard
          connectors={data.connectors}
          refs={data.refs}
          onSelectFile={onSelectFile}
        />
      )}
    </div>
  )
}
