// ZhiweiInspectorPanel: unified matte docked right inspector with Automatic Activation 2-tab rail (态势 / 产物).
import { useId, useRef, useState } from 'react'
import type { KeyboardEvent } from 'react'
import {
  Activity,
  ArrowRight,
  Bell,
  BookOpen,
  Bot,
  Box,
  ChevronDown,
  ChevronRight,
  Copy,
  Download,
  FileCode2,
  FileText,
  Globe,
  PanelRightClose,
  Plug,
  Search,
  Sparkles,
  Terminal,
} from 'lucide-react'
import type { TodoItem } from '../../api/ai'
import type { ConnectorIconKind, PanelData } from '../../components/ai/PanelSections'
import { ArtifactIcon } from '../../components/ai/ArtifactIcon'
import { getArtifactIconTone } from '../../components/ai/artifactModel'
import { TurnTodoStrip } from '../../components/ai/TurnTodoStrip'
import { ZhiweiHudSubagentLanes } from '../../components/ai/ZhiweiHudSubagentLanes'
import {
  ClayBreatheDot,
  PulseRunningDot,
  truncateFileName,
} from '../../components/ui'
import { useMessage } from '../../components/ui/use-message'
import { copyTextToClipboard } from '../../lib/clipboard'
import { fmtSize, formatDateTime, formatTime } from '../../lib/format'
import { describeTool } from '../../lib/toolLabel'
import { useZhiweiClock } from '../../lib/zhiweiClock'
import type { LiveWriteBuffer, SubagentLiveItem } from '../../stores/useZhiweiStore'
import type { TodoSource } from '../../stores/zhiweiLifecycleModel'
import type { ArtifactCategory, ClassifiedOutputFile } from './zhiweiHudModel'

export type InspectorTab = 'situation' | 'artifacts'

export interface ZhiweiInspectorPanelProps {
  streaming: boolean
  todos: TodoItem[]
  todoSource?: TodoSource | null
  subagents: Record<string, SubagentLiveItem>
  focusedSubagentId?: string | null
  outputs: ClassifiedOutputFile[]
  panelData: PanelData
  liveWrite: LiveWriteBuffer | null
  activeTab?: InspectorTab
  onTabChange?: (tab: InspectorTab) => void
  nowMs?: number
  onClose: () => void
  onSelectArtifact: (path: string) => void
  onDownloadArtifact: (path: string) => void
}

function baseName(path: string): string {
  return path.split('/').pop() ?? path
}

function splitStemAndExt(fileName: string): { stem: string; ext: string } {
  const dotIdx = fileName.lastIndexOf('.')
  const hasExt = dotIdx > 0 && dotIdx < fileName.length - 1 && fileName.length - dotIdx <= 10
  return {
    stem: hasExt ? fileName.slice(0, dotIdx) : fileName,
    ext: hasExt ? fileName.slice(dotIdx) : '',
  }
}

function ConnectorIcon({ kind }: { kind: ConnectorIconKind }) {
  const cls = 'text-[var(--cds-text-secondary)] shrink-0'
  switch (kind) {
    case 'web':
      return <Globe size={13} className={cls} aria-hidden="true" />
    case 'k8s':
      return <Box size={13} className={cls} aria-hidden="true" />
    case 'logs':
      return <FileText size={13} className={cls} aria-hidden="true" />
    case 'metrics':
      return <Activity size={13} className={cls} aria-hidden="true" />
    case 'alerts':
      return <Bell size={13} className={cls} aria-hidden="true" />
    case 'terminal':
      return <Terminal size={13} className={cls} aria-hidden="true" />
    case 'search':
      return <Search size={13} className={cls} aria-hidden="true" />
    case 'skill':
      return <BookOpen size={13} className={cls} aria-hidden="true" />
    case 'agent':
      return <Bot size={13} className={cls} aria-hidden="true" />
    case 'diag':
    case 'connector':
    default:
      return <Plug size={13} className={cls} aria-hidden="true" />
  }
}

function ArtifactIconTile({
  category,
  streaming,
}: {
  category: ArtifactCategory
  streaming?: boolean
}) {
  if (streaming) {
    return (
      <span className="w-8 h-8 rounded-[8px] bg-[var(--cds-tint-interact)] inline-flex items-center justify-center shrink-0">
        <PulseRunningDot />
      </span>
    )
  }

  const tone = getArtifactIconTone(category === 'other' ? 'code' : category)
  return (
    <span
      className="w-8 h-8 rounded-[8px] inline-flex items-center justify-center shrink-0"
      style={{ backgroundColor: tone.bg, color: tone.color }}
    >
      <ArtifactIcon kind={category} size={15} />
    </span>
  )
}

function InspectorArtifactCard({
  item,
  onSelect,
  onCopyPath,
  onDownload,
}: {
  item: ClassifiedOutputFile
  onSelect: () => void
  onCopyPath: () => void
  onDownload: () => void
}) {
  const fileName = baseName(item.path)
  const { stem, ext } = splitStemAndExt(fileName)
  const isTurnDeliverable = item.turnChange !== 'existing'

  const metaParts: string[] = []
  if (item.size != null && item.size > 0) metaParts.push(fmtSize(item.size))
  let fullTimeStr = ''
  if (item.mtime) {
    const iso =
      typeof item.mtime === 'number'
        ? new Date(item.mtime < 1e12 ? item.mtime * 1000 : item.mtime).toISOString()
        : item.mtime
    const t = formatTime(iso)
    if (t && t !== '—') metaParts.push(t)
    const dt = formatDateTime(iso)
    if (dt && dt !== '—') fullTimeStr = dt
  }

  const metaLine = item.streaming
    ? `正在写入${item.lineCount ? ` · ${item.lineCount} 行` : ''}`
    : metaParts.join(' · ') || item.path

  // At most 1 status pill: 写入中 > 新建 > 更新
  const statusPill = item.streaming
    ? { label: '写入中', cls: 'bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)]' }
    : item.turnChange === 'created'
      ? { label: '新建', cls: 'bg-[var(--cds-tint-brand)] text-[var(--cds-text-primary)]' }
      : item.turnChange === 'updated'
        ? { label: '更新', cls: 'bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)]' }
        : null

  return (
    <div
      data-cds="InspectorArtifactCard"
      data-turn-deliverable={isTurnDeliverable ? 'true' : undefined}
      data-turn-change={item.turnChange}
      className="ai-hover-host flex items-center rounded-[10px] cds-card-interactive bg-[var(--cds-surface-2)] transition-colors motion-reduce:transition-none"
    >
      <button
        type="button"
        onClick={onSelect}
        title={`点击预览 ${item.path}${fullTimeStr ? ` (${fullTimeStr})` : ''}`}
        className="flex items-center gap-2.5 flex-1 min-w-0 border-0 bg-transparent px-3 py-2.5 text-left cursor-pointer font-[inherit]"
      >
        <ArtifactIconTile category={item.category} streaming={item.streaming} />

        <div className="flex-1 min-w-0">
          <div className="flex items-center gap-1.5 min-w-0">
            {item.unread && (
              <span
                data-cds="ArtifactUnreadDot"
                className="w-1.5 h-1.5 rounded-full bg-[var(--cds-clay)] shrink-0"
                aria-hidden="true"
              />
            )}
            <span className="text-body font-medium text-[var(--cds-text-primary)] truncate min-w-0 flex-1">
              <span>{stem}</span>
              {ext && <span className="text-[var(--cds-text-tertiary)] font-normal">{ext}</span>}
            </span>
            {statusPill && (
              <span
                className={`px-1.5 py-0.5 rounded-full text-caption font-medium shrink-0 ${statusPill.cls}`}
              >
                {statusPill.label}
              </span>
            )}
          </div>

          <div className="mt-0.5 text-caption text-[var(--cds-text-tertiary)] tabular-nums truncate">
            {metaLine}
          </div>
        </div>
      </button>

      <div className="ai-hover-actions pr-2 flex items-center gap-0.5 shrink-0">
        <button
          type="button"
          aria-label={`复制路径 ${fileName}`}
          title="复制路径"
          onClick={(e) => {
            e.stopPropagation()
            onCopyPath()
          }}
          className="inline-flex items-center justify-center w-[26px] h-[26px] border-0 rounded-[var(--cds-radius-xs)] bg-transparent text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-primary)] hover:bg-[var(--cds-surface-4)] cursor-pointer transition-colors motion-reduce:transition-none"
        >
          <Copy size={13} aria-hidden="true" />
        </button>
        {!item.streaming && (
          <button
            type="button"
            aria-label={`下载 ${fileName}`}
            title="下载"
            onClick={(e) => {
              e.stopPropagation()
              onDownload()
            }}
            className="inline-flex items-center justify-center w-[26px] h-[26px] border-0 rounded-[var(--cds-radius-xs)] bg-transparent text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-primary)] hover:bg-[var(--cds-surface-4)] cursor-pointer transition-colors motion-reduce:transition-none"
          >
            <Download size={13} aria-hidden="true" />
          </button>
        )}
      </div>
    </div>
  )
}

export function ZhiweiInspectorPanel({
  streaming,
  todos,
  todoSource,
  subagents,
  focusedSubagentId,
  outputs,
  panelData,
  liveWrite,
  activeTab: controlledTab,
  onTabChange,
  nowMs: externalNowMs,
  onClose,
  onSelectArtifact,
  onDownloadArtifact,
}: ZhiweiInspectorPanelProps) {
  const message = useMessage()
  const idPrefix = useId()
  const [internalTab, setInternalTab] = useState<InspectorTab>('situation')
  const currentTab: InspectorTab = controlledTab ?? internalTab

  const situationTabRef = useRef<HTMLButtonElement | null>(null)
  const artifactsTabRef = useRef<HTMLButtonElement | null>(null)

  const selectTab = (next: InspectorTab) => {
    if (controlledTab === undefined) setInternalTab(next)
    onTabChange?.(next)
  }

  const handleTabKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    let next: InspectorTab | null = null
    if (e.key === 'ArrowRight' || e.key === 'ArrowLeft') {
      next = currentTab === 'situation' ? 'artifacts' : 'situation'
    } else if (e.key === 'Home') {
      next = 'situation'
    } else if (e.key === 'End') {
      next = 'artifacts'
    }
    if (!next) return
    e.preventDefault()
    selectTab(next)
    const targetEl = next === 'situation' ? situationTabRef.current : artifactsTabRef.current
    targetEl?.focus()
  }

  const subagentItems = Object.values(subagents).toSorted((a, b) => a.startedAt - b.startedAt)
  const runningSubagentCount = subagentItems.filter((s) => s.status === 'running').length
  const internalNowMs = useZhiweiClock(
    runningSubagentCount > 0 && externalNowMs === undefined,
    500,
  )
  const nowMs = externalNowMs ?? internalNowMs

  const [todosOpen, setTodosOpen] = useState(true)
  const [expandedSubagents, setExpandedSubagents] = useState<Record<string, boolean>>({})
  const [prevFocusedSubId, setPrevFocusedSubId] = useState(focusedSubagentId)
  if (prevFocusedSubId !== focusedSubagentId) {
    setPrevFocusedSubId(focusedSubagentId)
    if (focusedSubagentId) {
      setExpandedSubagents((prev) => ({ ...prev, [focusedSubagentId]: true }))
    }
  }
  const [historyExpanded, setHistoryExpanded] = useState(false)
  const [contextOpen, setContextOpen] = useState(false)

  const completedTodos = todos.filter((t) => t.status === 'completed').length
  const unreadCount = outputs.filter((o) => o.unread).length
  const turnOutputs = outputs.filter((o) => o.turnChange !== 'existing')
  const historyOutputs = outputs.filter((o) => o.turnChange === 'existing')
  const visibleHistoryOutputs = historyOutputs.slice(0, 4)
  const hiddenHistoryOutputs = historyOutputs.slice(4)

  const runningTool = panelData.timeline.findLast((t) => t.status === 'running')
  const activeToolLabel =
    streaming && runningTool
      ? describeTool(runningTool.name, runningTool.input).text ||
        runningTool.description ||
        runningTool.name
      : null

  const liveWriteLines = liveWrite?.content
    ? liveWrite.content.split('\n').length
    : liveWrite?.newString
      ? liveWrite.newString.split('\n').length
      : 0

  const hasContext = panelData.connectors.length > 0 || panelData.refs.length > 0
  const hasDeliverableCallout = Boolean(liveWrite?.streaming && liveWrite.path) || turnOutputs.length > 0
  const hasSituationContent =
    todos.length > 0 || subagentItems.length > 0 || hasDeliverableCallout
  const hasAnyInspectorData = hasSituationContent || outputs.length > 0 || hasContext

  const handleCopyPath = async (path: string) => {
    const ok = await copyTextToClipboard(path)
    if (ok) message.success('已复制路径')
    else message.error('复制失败')
  }

  const renderArtifact = (item: ClassifiedOutputFile) => (
    <InspectorArtifactCard
      key={item.path}
      item={item}
      onSelect={() => onSelectArtifact(item.path)}
      onCopyPath={() => void handleCopyPath(item.path)}
      onDownload={() => onDownloadArtifact(item.path)}
    />
  )

  const handleDeliverableCalloutClick = () => {
    if (liveWrite?.streaming && liveWrite.path) {
      onSelectArtifact(liveWrite.path)
      return
    }
    if (turnOutputs.length === 1) {
      onSelectArtifact(turnOutputs[0].path)
      return
    }
    selectTab('artifacts')
  }

  const situationTabId = `${idPrefix}-tab-situation`
  const artifactsTabId = `${idPrefix}-tab-artifacts`
  const situationPanelId = `${idPrefix}-panel-situation`
  const artifactsPanelId = `${idPrefix}-panel-artifacts`

  return (
    <aside
      data-cds="ZhiweiFloatingHud"
      data-inspector-panel="true"
      aria-label="现场态势与产物"
      className="w-full h-full min-h-0 flex flex-col bg-[var(--cds-surface-1)] text-[var(--cds-text-primary)] overflow-hidden"
    >
      {/* Top 44px unified header aligned with ZhiweiHeader */}
      <div className="h-11 shrink-0 flex items-center justify-between gap-2 px-3 border-b border-[var(--cds-border-subtle)] bg-[var(--cds-surface-1)]">
        <button
          type="button"
          aria-label="收起右侧面板"
          title="收起右侧面板"
          onClick={onClose}
          className="order-last inline-flex items-center justify-center w-7 h-7 border-0 rounded-[var(--cds-radius-sm)] bg-transparent text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-primary)] hover:bg-[var(--cds-alpha-1)] cursor-pointer shrink-0 transition-colors motion-reduce:transition-none"
        >
          <PanelRightClose size={14} aria-hidden="true" />
        </button>
        <div
          role="tablist"
          aria-label="右侧检视视图"
          className="inline-flex items-center gap-1 min-w-0"
        >
          <button
            ref={situationTabRef}
            id={situationTabId}
            type="button"
            role="tab"
            aria-selected={currentTab === 'situation'}
            aria-controls={situationPanelId}
            tabIndex={currentTab === 'situation' ? 0 : -1}
            onClick={() => selectTab('situation')}
            onKeyDown={handleTabKeyDown}
            className={
              currentTab === 'situation'
                ? 'h-7 px-2.5 rounded-[7px] border-0 inline-flex items-center gap-1.5 text-footnote font-medium bg-[var(--cds-surface-3)] text-[var(--cds-text-primary)] shadow-[var(--cds-pill-active-shadow)] cursor-pointer font-[inherit] transition-colors motion-reduce:transition-none'
                : 'h-7 px-2.5 rounded-[7px] border-0 inline-flex items-center gap-1.5 text-footnote font-medium bg-transparent text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-primary)] hover:bg-[var(--cds-alpha-1)] cursor-pointer font-[inherit] transition-colors motion-reduce:transition-none'
            }
          >
            <span>态势</span>
            {todos.length > 0 ? (
              <span className="text-caption tabular-nums text-[var(--cds-text-tertiary)]">
                {completedTodos}/{todos.length}
              </span>
            ) : streaming || runningSubagentCount > 0 ? (
              <ClayBreatheDot />
            ) : null}
          </button>

          <button
            ref={artifactsTabRef}
            id={artifactsTabId}
            type="button"
            role="tab"
            aria-selected={currentTab === 'artifacts'}
            aria-controls={artifactsPanelId}
            tabIndex={currentTab === 'artifacts' ? 0 : -1}
            onClick={() => selectTab('artifacts')}
            onKeyDown={handleTabKeyDown}
            className={
              currentTab === 'artifacts'
                ? 'h-7 px-2.5 rounded-[7px] border-0 inline-flex items-center gap-1.5 text-footnote font-medium bg-[var(--cds-surface-3)] text-[var(--cds-text-primary)] shadow-[var(--cds-pill-active-shadow)] cursor-pointer font-[inherit] transition-colors motion-reduce:transition-none'
                : 'h-7 px-2.5 rounded-[7px] border-0 inline-flex items-center gap-1.5 text-footnote font-medium bg-transparent text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-primary)] hover:bg-[var(--cds-alpha-1)] cursor-pointer font-[inherit] transition-colors motion-reduce:transition-none'
            }
          >
            <span>产物</span>
            {outputs.length > 0 && (
              <span className="text-caption tabular-nums text-[var(--cds-text-tertiary)]">
                {outputs.length}
              </span>
            )}
            {unreadCount > 0 && (
              <span
                data-cds="TabUnreadDot"
                className="w-1.5 h-1.5 rounded-full bg-[var(--cds-clay)] shrink-0"
                aria-hidden="true"
              />
            )}
          </button>
        </div>
      </div>

      {/* Tabpanel 1: 态势 */}
      <div
        id={situationPanelId}
        role="tabpanel"
        tabIndex={0}
        aria-labelledby={situationTabId}
        hidden={currentTab !== 'situation'}
        className={
          currentTab === 'situation'
            ? 'flex-1 min-h-0 flex flex-col overflow-hidden'
            : 'hidden'
        }
      >
        {currentTab === 'situation' && (
          <>
            <div className="flex-1 min-h-0 overflow-y-auto cds-scroll-mask-y p-3 flex flex-col gap-3">
              {!hasAnyInspectorData ? (
                <div className="flex-1 flex flex-col items-center justify-center text-center px-4 py-10 gap-2">
                  <span className="inline-flex items-center justify-center w-10 h-10 rounded-[12px] bg-[var(--cds-surface-2)] text-[var(--cds-text-tertiary)]">
                    <Sparkles size={16} aria-hidden="true" />
                  </span>
                  <div className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                    暂无执行进度或产出文件
                  </div>
                  <div className="text-caption text-[var(--cds-text-muted)] max-w-[230px]">
                    发起排查或生成报告后，步骤、子代理与产物将在此实时汇总
                  </div>
                </div>
              ) : (
                <>
                  <TurnTodoStrip
                    todos={todos}
                    todoSource={todoSource}
                    streaming={streaming}
                    open={todosOpen}
                    completedCount={completedTodos}
                    activeToolLabel={activeToolLabel}
                    onToggleOpen={() => setTodosOpen((v) => !v)}
                  />

                  <ZhiweiHudSubagentLanes
                    items={subagentItems}
                    runningCount={runningSubagentCount}
                    nowMs={nowMs}
                    focusedSubagentId={focusedSubagentId}
                    expandedSubagents={expandedSubagents}
                    onToggleExpand={(id, nextOpen) =>
                      setExpandedSubagents((prev) => ({ ...prev, [id]: nextOpen }))
                    }
                  />

                  {hasDeliverableCallout && (
                    <button
                      type="button"
                      data-cds="SituationDeliverableCallout"
                      onClick={handleDeliverableCalloutClick}
                      className="w-full rounded-[10px] border-0 cds-card-interactive bg-[var(--cds-surface-2)] px-3 py-2.5 flex items-center justify-between gap-2.5 text-left cursor-pointer font-[inherit] transition-colors motion-reduce:transition-none"
                    >
                      <span className="flex items-center gap-2.5 min-w-0 flex-1">
                        {liveWrite?.streaming && liveWrite.path ? (
                          <span className="w-7 h-7 rounded-[7px] bg-[var(--cds-tint-interact)] inline-flex items-center justify-center shrink-0">
                            <PulseRunningDot />
                          </span>
                        ) : (
                          <span className="w-7 h-7 rounded-[7px] bg-[var(--cds-tint-brand)] text-[var(--cds-clay)] inline-flex items-center justify-center shrink-0">
                            <FileText size={14} aria-hidden="true" />
                          </span>
                        )}
                        <span className="min-w-0 flex-1">
                          <span className="block text-footnote font-medium text-[var(--cds-text-primary)] truncate tabular-nums">
                            {liveWrite?.streaming && liveWrite.path
                              ? `正在写入 ${baseName(liveWrite.path)}${liveWriteLines > 0 ? ` · ${liveWriteLines} 行` : ''}`
                              : `本轮已生成 ${turnOutputs.length} 项产物`}
                          </span>
                          <span className="block text-caption text-[var(--cds-text-tertiary)] truncate tabular-nums">
                            {liveWrite?.streaming && liveWrite.path
                              ? '点击实时预览写入内容'
                              : turnOutputs.length === 1
                                ? baseName(turnOutputs[0].path)
                                : `最新：${baseName(turnOutputs[0].path)}`}
                          </span>
                        </span>
                      </span>
                      <span className="inline-flex items-center gap-1 text-caption font-medium text-[var(--cds-interact-text)] shrink-0">
                        <span>查看</span>
                        <ArrowRight size={12} aria-hidden="true" />
                      </span>
                    </button>
                  )}

                  {!hasSituationContent && outputs.length > 0 && (
                    <button
                      type="button"
                      onClick={() => selectTab('artifacts')}
                      className="w-full rounded-[10px] border-0 cds-card-interactive bg-[var(--cds-surface-2)] px-3 py-2.5 flex items-center justify-between gap-2 text-left cursor-pointer font-[inherit] transition-colors motion-reduce:transition-none"
                    >
                      <span className="text-footnote text-[var(--cds-text-secondary)] tabular-nums">
                        当前会话共有 {outputs.length} 项产物
                      </span>
                      <span className="inline-flex items-center gap-1 text-caption font-medium text-[var(--cds-interact-text)] shrink-0">
                        <span>查看产物</span>
                        <ArrowRight size={12} aria-hidden="true" />
                      </span>
                    </button>
                  )}

                  {!hasSituationContent && outputs.length === 0 && hasContext && (
                    <div className="flex-1 flex flex-col items-center justify-center text-center px-4 py-10 gap-2">
                      <span className="inline-flex items-center justify-center w-10 h-10 rounded-[12px] bg-[var(--cds-surface-2)] text-[var(--cds-text-tertiary)]">
                        <Sparkles size={16} aria-hidden="true" />
                      </span>
                      <div className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                        当前无进行中的步骤或子代理
                      </div>
                      <div className="text-caption text-[var(--cds-text-muted)] max-w-[230px]">
                        可展开底部上下文条查看本轮使用的连接器与引用
                      </div>
                    </div>
                  )}
                </>
              )}
            </div>

            {/* Bottom Collapsible Context Row (collapsed by default) */}
            {hasContext && (
              <div
                data-cds="InspectorContextBar"
                className="shrink-0 border-t border-[var(--cds-border-subtle)] bg-[var(--cds-surface-1)]"
              >
                <button
                  type="button"
                  onClick={() => setContextOpen((v) => !v)}
                  aria-expanded={contextOpen}
                  className="w-full h-8 px-3 flex items-center justify-between gap-2 border-0 bg-transparent hover:bg-[var(--cds-alpha-1)] text-left cursor-pointer font-[inherit] transition-colors motion-reduce:transition-none"
                >
                  <span className="inline-flex items-center gap-1.5 text-caption font-medium text-[var(--cds-text-tertiary)]">
                    {contextOpen ? (
                      <ChevronDown size={13} aria-hidden="true" />
                    ) : (
                      <ChevronRight size={13} aria-hidden="true" />
                    )}
                    <span>上下文</span>
                  </span>
                  <span className="text-caption text-[var(--cds-text-muted)] tabular-nums truncate">
                    {[
                      panelData.connectors.length > 0 ? `${panelData.connectors.length} 连接器` : '',
                      panelData.refs.length > 0 ? `${panelData.refs.length} 引用` : '',
                    ]
                      .filter(Boolean)
                      .join(' · ')}
                  </span>
                </button>

                <div className="cds-grid-collapse" inert={!contextOpen} data-open={contextOpen ? 'true' : 'false'}>
                  <div className="cds-grid-collapse-inner">
                    <div className="max-h-[180px] overflow-y-auto px-3 pb-2.5 pt-1 flex flex-col gap-1.5">
                      {panelData.connectors.length > 0 && (
                        <div className="flex flex-col gap-1">
                          {panelData.connectors.map((c) => (
                            <div key={c.id} className="flex items-center gap-2 px-1 py-0.5">
                              <ConnectorIcon kind={c.iconKind} />
                              <span className="text-footnote text-[var(--cds-text-secondary)] truncate flex-1 min-w-0">
                                {c.label}
                              </span>
                            </div>
                          ))}
                        </div>
                      )}

                      {panelData.refs.length > 0 && (
                        <div className="flex flex-col gap-1">
                          {panelData.refs.map((r) => {
                            const canClick = r.clickable !== false
                            const displayName = r.kind === '引用' ? r.path : baseName(r.path)
                            const { head, ext } = truncateFileName(displayName, 22)
                            return canClick ? (
                              <button
                                key={`${r.kind}:${r.path}`}
                                type="button"
                                onClick={() => onSelectArtifact(r.path)}
                                title={`点击预览 ${r.path}`}
                                className="w-full flex items-center gap-2 px-1.5 py-1 rounded-[var(--cds-radius-sm)] border-0 bg-transparent hover:bg-[var(--cds-alpha-1)] text-left cursor-pointer font-[inherit] transition-colors motion-reduce:transition-none"
                              >
                                <FileCode2
                                  size={13}
                                  className="text-[var(--cds-text-secondary)] shrink-0"
                                  aria-hidden="true"
                                />
                                <span className="flex-1 min-w-0 text-footnote text-[var(--cds-text-primary)] truncate">
                                  <span>{head}</span>
                                  {ext && <span className="text-[var(--cds-text-tertiary)]">{ext}</span>}
                                </span>
                                <span className="text-caption text-[var(--cds-text-muted)] shrink-0">
                                  {r.kind}
                                </span>
                              </button>
                            ) : (
                              <div
                                key={`${r.kind}:${r.path}`}
                                title={r.path}
                                className="flex items-center gap-2 px-1.5 py-1"
                              >
                                <FileCode2
                                  size={13}
                                  className="text-[var(--cds-text-tertiary)] shrink-0"
                                  aria-hidden="true"
                                />
                                <span className="flex-1 min-w-0 text-footnote text-[var(--cds-text-secondary)] truncate">
                                  <span>{head}</span>
                                  {ext && <span className="text-[var(--cds-text-tertiary)]">{ext}</span>}
                                </span>
                                <span className="text-caption text-[var(--cds-text-muted)] shrink-0">
                                  {r.kind}
                                </span>
                              </div>
                            )
                          })}
                        </div>
                      )}
                    </div>
                  </div>
                </div>
              </div>
            )}
          </>
        )}
      </div>

      {/* Tabpanel 2: 产物 */}
      <div
        id={artifactsPanelId}
        role="tabpanel"
        tabIndex={0}
        aria-labelledby={artifactsTabId}
        hidden={currentTab !== 'artifacts'}
        className={
          currentTab === 'artifacts'
            ? 'flex-1 min-h-0 overflow-y-auto cds-scroll-mask-y p-3 flex flex-col gap-4'
            : 'hidden'
        }
      >
        {currentTab === 'artifacts' &&
          (outputs.length === 0 ? (
            <div className="flex-1 flex flex-col items-center justify-center text-center px-4 py-10 gap-2">
              <span className="inline-flex items-center justify-center w-10 h-10 rounded-[12px] bg-[var(--cds-surface-2)] text-[var(--cds-text-tertiary)]">
                <FileText size={16} aria-hidden="true" />
              </span>
              <div className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                暂无产物文件
              </div>
              <div className="text-caption text-[var(--cds-text-muted)] max-w-[230px]">
                诊断生成的 HTML 报告、Markdown 结论或配置文件将在此列出
              </div>
            </div>
          ) : (
            <>
              {turnOutputs.length > 0 && (
                <section aria-label="本轮交付" className="flex flex-col gap-1.5">
                  <div className="px-0.5 text-caption font-semibold text-[var(--cds-text-tertiary)] tabular-nums">
                    本轮交付 · {turnOutputs.length}
                  </div>
                  <div className="flex flex-col gap-1.5">
                    {turnOutputs.map(renderArtifact)}
                  </div>
                </section>
              )}

              {historyOutputs.length > 0 && (
                <section aria-label="历史产物" className="flex flex-col gap-1.5">
                  <div className="px-0.5 text-caption font-semibold text-[var(--cds-text-tertiary)] tabular-nums">
                    历史产物 · {historyOutputs.length}
                  </div>

                  <div className="flex flex-col gap-1.5">
                    {visibleHistoryOutputs.map(renderArtifact)}
                  </div>

                  {hiddenHistoryOutputs.length > 0 && (
                    <>
                      <div
                        className="cds-grid-collapse"
                        inert={!historyExpanded}
                        data-open={historyExpanded ? 'true' : 'false'}
                      >
                        <div className="cds-grid-collapse-inner">
                          <div className="flex flex-col gap-1.5 pt-1.5">
                            {hiddenHistoryOutputs.map(renderArtifact)}
                          </div>
                        </div>
                      </div>

                      <button
                        type="button"
                        aria-expanded={historyExpanded}
                        onClick={() => setHistoryExpanded((v) => !v)}
                        className="mt-0.5 inline-flex items-center gap-1 self-start border-0 bg-transparent px-0.5 py-0.5 text-caption font-medium text-[var(--cds-interact-text)] cursor-pointer font-[inherit]"
                      >
                        {historyExpanded ? (
                          <>
                            <ChevronDown size={12} aria-hidden="true" />
                            <span>收起历史产物</span>
                          </>
                        ) : (
                          <>
                            <ChevronRight size={12} aria-hidden="true" />
                            <span className="tabular-nums">
                              展开其余 {hiddenHistoryOutputs.length} 项历史产物
                            </span>
                          </>
                        )}
                      </button>
                    </>
                  )}
                </section>
              )}
            </>
          ))}
      </div>
    </aside>
  )
}
