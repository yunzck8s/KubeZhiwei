// 顶栏状态胶囊、底部单行运行态条与共用速查浮层（340px Portal）。
import { useState, type ReactElement, type ReactNode } from 'react'
import { ChevronDown, ChevronUp, PanelRight, Pin, X } from 'lucide-react'
import type { TodoItem } from '../../api/ai'
import type { PanelData } from '../../components/ai/PanelSections'
import { StatusDot } from '../../components/ui'
import type { StatusDotKind } from '../../components/ui'
import { Popover, PopoverClose, PopoverContent, PopoverTrigger } from '../../components/ui/popover'
import type { SubagentLiveItem } from '../../stores/useZhiweiStore'
import { SubagentStatus } from './SubagentStatus'
import { HUD_LAYOUT } from './zhiweiHudModel'
import type { ClassifiedOutputFile, LiveFocusSummary } from './zhiweiHudModel'
import { ZwButton } from './ui/primitives'

const PREVIEW_LIMIT = 6

function baseName(path: string): string {
  return path.split('/').pop() ?? path
}

function statusKindToDotKind(kind: LiveFocusSummary['statusKind']): StatusDotKind {
  if (kind === 'error' || kind === 'warning') return kind
  if (kind === 'ready') return 'ready'
  if (kind === 'streaming') return 'running'
  return 'unknown'
}

function todoDotKind(todo: TodoItem, streaming: boolean): StatusDotKind {
  if (todo.status === 'completed') return 'ready'
  if (todo.status === 'in_progress') return streaming ? 'running' : 'warning'
  return 'muted'
}

function progressBarStyle(summary: LiveFocusSummary) {
  const ratio = summary.totalTodos > 0 ? Math.max(0, Math.min(1, summary.completedTodos / summary.totalTodos)) : 0
  return { transform: `scaleX(${ratio.toFixed(3)})` }
}

export interface StatusPreviewProps {
  summary: LiveFocusSummary
  streaming: boolean
  todos: TodoItem[]
  subagents: Record<string, SubagentLiveItem>
  outputs: ClassifiedOutputFile[]
  connectors: PanelData['connectors']
  canDock: boolean
  isCompactViewport: boolean
  stageWidth: number
  splitSessionActive: boolean
  onSelectArtifact: (path: string) => void
  onOpenInspector: () => void
  onPreviewOpen?: () => void
}

export function ZhiweiStatusPreviewContent({
  summary,
  streaming,
  todos,
  subagents,
  outputs,
  connectors,
  canDock,
  isCompactViewport,
  stageWidth,
  splitSessionActive,
  onSelectArtifact,
  onOpenInspector,
}: StatusPreviewProps) {
  const subagentItems = Object.values(subagents)
  const turnOutputs = outputs.filter((o) => o.turnChange !== 'existing')
  const shownOutputs = turnOutputs.length > 0 ? turnOutputs : outputs
  const dotKind = statusKindToDotKind(summary.statusKind)
  const dockMinWidth = splitSessionActive ? HUD_LAYOUT.SPLIT_DOCK_MIN_WIDTH : HUD_LAYOUT.DOCK_MIN_WIDTH
  const sectionTitle = 'text-caption font-medium text-[var(--cds-text-tertiary)] tabular-nums'
  const hasAnyBody = todos.length > 0 || subagentItems.length > 0 || shownOutputs.length > 0 || connectors.length > 0

  return (
    <div data-cds="ZhiweiStatusPreview" className="flex flex-col gap-2.5">
      <div className="flex items-center gap-2 min-w-0">
        <StatusDot kind={dotKind} />
        <span
          title={summary.headline || '本轮态势'}
          className="flex-1 min-w-0 truncate text-footnote font-semibold text-[var(--cds-text-primary)]"
        >
          {summary.headline || '本轮态势'}
        </span>
        <PopoverClose
          aria-label="关闭"
          className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[var(--cds-radius-sm)] border-0 bg-transparent text-[var(--cds-text-tertiary)] hover:bg-[var(--cds-alpha-1)] hover:text-[var(--cds-text-primary)] cursor-pointer"
        >
          <X size={14} aria-hidden="true" />
        </PopoverClose>
      </div>

      {!hasAnyBody ? (
        <p className="m-0 text-footnote text-[var(--cds-text-tertiary)]">
          本轮还没有步骤、子代理或产物。
        </p>
      ) : (
        <>
          {todos.length > 0 && (
            <section className="flex flex-col gap-1">
              <div className={sectionTitle}>
                步骤 {summary.completedTodos}/{summary.totalTodos}
              </div>
              {todos.slice(0, PREVIEW_LIMIT).map((t, i) => (
                <div key={`${i}-${t.content}`} className="flex items-center gap-2 min-w-0">
                  <StatusDot kind={todoDotKind(t, streaming)} />
                  <span className="text-footnote text-[var(--cds-text-secondary)] truncate">
                    {t.status === 'in_progress' && streaming ? t.activeForm || t.content : t.content}
                  </span>
                </div>
              ))}
              {todos.length > PREVIEW_LIMIT && (
                <span className="text-caption text-[var(--cds-text-muted)] tabular-nums">
                  另有 {todos.length - PREVIEW_LIMIT} 项
                </span>
              )}
            </section>
          )}

          {subagentItems.length > 0 && (
            <section className="flex flex-col gap-1">
              <div className={sectionTitle}>子代理 ({subagentItems.length})</div>
              {subagentItems.slice(0, PREVIEW_LIMIT).map((sub) => (
                <div key={sub.id} className="flex items-center gap-2 min-w-0">
                  <SubagentStatus item={sub} />
                  <span className="text-footnote text-[var(--cds-text-secondary)] truncate">
                    {sub.description || sub.subagent_type || sub.name}
                  </span>
                </div>
              ))}
            </section>
          )}

          {shownOutputs.length > 0 && (
            <section className="flex flex-col gap-1.5">
              <div className={sectionTitle}>产物 ({shownOutputs.length})</div>
              <div className="flex flex-wrap gap-1.5">
                {shownOutputs.slice(0, PREVIEW_LIMIT).map((o) => (
                  <button
                    key={o.path}
                    type="button"
                    title={`预览 ${o.path}`}
                    onClick={() => onSelectArtifact(o.path)}
                    className="inline-flex h-7 max-w-full items-center gap-1.5 rounded-[var(--cds-radius-sm)] border-0 bg-[var(--cds-surface-3)] px-2 text-footnote text-[var(--cds-text-primary)] hover:bg-[var(--cds-surface-4)] cursor-pointer font-[inherit]"
                  >
                    <span className="shrink-0 rounded-[var(--cds-radius-xs)] bg-[var(--cds-surface-4)] px-1 py-px text-caption font-medium text-[var(--cds-text-secondary)]">
                      {o.typeBadge}
                    </span>
                    <span className="truncate">{baseName(o.path)}</span>
                    {o.streaming && (
                      <span className="shrink-0 rounded-full bg-[var(--cds-tint-interact)] px-1.5 text-caption text-[var(--cds-interact-text)]">
                        写入中
                      </span>
                    )}
                    {o.unread && (
                      <span
                        data-cds="ArtifactUnreadDot"
                        aria-label="未读"
                        className="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--cds-clay)]"
                      />
                    )}
                  </button>
                ))}
              </div>
            </section>
          )}

          {connectors.length > 0 && (
            <section className="flex flex-col gap-1">
              <div className={sectionTitle}>连接器 ({connectors.length})</div>
              <span className="text-footnote text-[var(--cds-text-secondary)]">
                {connectors.map((c) => c.label).join('、')}
              </span>
            </section>
          )}
        </>
      )}

      <div className="flex items-center gap-2 border-t border-[var(--cds-border-subtle)] pt-2.5 mt-0.5">
        {canDock ? (
          <>
            <ZwButton variant="tinted" size="xxs" onClick={onOpenInspector}>
              <Pin size={12} aria-hidden="true" />
              <span>固定到右侧</span>
            </ZwButton>
            <span className="text-caption text-[var(--cds-text-tertiary)]">偏好会记住</span>
          </>
        ) : isCompactViewport ? (
          <ZwButton variant="tinted" size="xxs" onClick={onOpenInspector}>
            <PanelRight size={12} aria-hidden="true" />
            <span>展开完整检视台</span>
          </ZwButton>
        ) : (
          <span className="text-caption text-[var(--cds-text-tertiary)] tabular-nums">
            舞台 {Math.round(stageWidth)}px，不足 {dockMinWidth}px，以浮层查看
          </span>
        )}
      </div>
    </div>
  )
}

function StatusPopover({ preview, side, children }: {
  preview: StatusPreviewProps
  side: 'top' | 'bottom'
  children: (open: boolean) => ReactNode
}) {
  const [open, setOpen] = useState(false)
  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next)
        if (next) preview.onPreviewOpen?.()
      }}
    >
      {children(open)}
      <PopoverContent
        side={side}
        align="end"
        sideOffset={side === 'top' ? 8 : 6}
        className="w-[340px] max-w-[calc(100vw-24px)] max-h-[min(460px,72vh)] overflow-y-auto p-3"
      >
        <ZhiweiStatusPreviewContent
          {...preview}
          onSelectArtifact={(path) => {
            setOpen(false)
            preview.onSelectArtifact(path)
          }}
          onOpenInspector={() => {
            setOpen(false)
            preview.onOpenInspector()
          }}
        />
      </PopoverContent>
    </Popover>
  )
}

export interface ZhiweiHeaderCapsuleProps {
  preview: StatusPreviewProps
  hasSignal: boolean
  rightDocked: boolean
  rightArtifactOpen?: boolean
  hasUnseenContent: boolean
  onToggleRight: () => void
}

export function ZhiweiHeaderCapsule({
  preview,
  hasSignal,
  rightDocked,
  rightArtifactOpen = false,
  hasUnseenContent,
  onToggleRight,
}: ZhiweiHeaderCapsuleProps) {
  const { canDock, isCompactViewport, summary, subagents } = preview
  const usePopover = !canDock && !isCompactViewport && !rightDocked
  const withPreview = (trigger: ReactElement) => usePopover ? (
    <StatusPopover preview={preview} side="bottom">
      {() => <PopoverTrigger render={trigger} />}
    </StatusPopover>
  ) : trigger
  const dotKind = statusKindToDotKind(summary.statusKind)
  const subagentTotal = Object.keys(subagents).length
  const newArtifactCount = summary.unreadCount > 0 ? summary.unreadCount : summary.turnOutputCount

  const tailIcon = canDock || isCompactViewport ? (
    <PanelRight size={15} aria-hidden="true" className="zw-cap-ico shrink-0" />
  ) : (
    <ChevronDown size={15} aria-hidden="true" className="zw-cap-ico shrink-0" />
  )

  const capsuleInner = (withHead: boolean) => (
    <>
      <StatusDot kind={dotKind} />
      {withHead && (
        <span title={summary.headline} className="zw-cap-head truncate">
          {summary.headline}
        </span>
      )}
      {summary.totalTodos > 0 && (
        <span className="zw-cap-num tabular-nums shrink-0">
          {summary.completedTodos}/{summary.totalTodos}
        </span>
      )}
      {withHead && (subagentTotal > 0 || newArtifactCount > 0) && (
        <span className="zw-cap-extra inline-flex items-center gap-2 shrink-0 tabular-nums">
          {summary.runningSubagents > 0 ? (
            <span>{summary.runningSubagents} 个子代理运行中</span>
          ) : subagentTotal > 0 ? (
            <span>{subagentTotal} 个子代理</span>
          ) : null}
          {newArtifactCount > 0 && (
            <span className="inline-flex items-center gap-1">
              {summary.unreadCount > 0 && (
                <span
                  data-cds="HeaderUnreadBadge"
                  aria-hidden="true"
                  className="h-1.5 w-1.5 rounded-full bg-[var(--cds-clay)]"
                />
              )}
              <span>
                {newArtifactCount} {summary.unreadCount > 0 ? '个新产物' : '个产物'}
              </span>
            </span>
          )}
        </span>
      )}
      {tailIcon}
      {summary.totalTodos > 0 && (
        <span aria-hidden="true" className="zw-cap-bar" style={progressBarStyle(summary)} />
      )}
    </>
  )

  const closeLabel = rightArtifactOpen ? '关闭产物预览' : '收起检视台'
  if (!hasSignal) {
    const label = rightDocked ? closeLabel : canDock ? '展开检视台' : isCompactViewport ? '查看检视台' : '查看态势'
    const iconBtn = (
      <button
        type="button"
        data-cds="ZhiweiHeaderCapsule"
        data-split-trigger=""
        data-docked={rightDocked ? 'true' : 'false'}
        aria-label={label}
        title={label}
        aria-pressed={usePopover ? undefined : rightDocked}
        onClick={usePopover ? undefined : onToggleRight}
        className="relative inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--cds-radius-sm)] border-0 bg-transparent text-[var(--cds-text-secondary)] hover:bg-[var(--cds-surface-3)] hover:text-[var(--cds-text-primary)] aria-pressed:bg-[var(--cds-tint-interact)] aria-pressed:text-[var(--cds-interact-text)] aria-expanded:bg-[var(--cds-tint-interact)] aria-expanded:text-[var(--cds-interact-text)] cursor-pointer"
      >
        <PanelRight size={15} aria-hidden="true" />
        {!rightDocked && hasUnseenContent && (
          <span
            data-cds="HeaderUnreadBadge"
            aria-hidden="true"
            className="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-[var(--cds-clay)]"
          />
        )}
      </button>
    )
    return withPreview(iconBtn)
  }

  if (rightDocked) {
    return (
      <button
        type="button"
        data-cds="ZhiweiHeaderCapsule"
        data-split-trigger=""
        data-docked="true"
        aria-pressed="true"
        aria-label={`${closeLabel}：${summary.headline}`}
        title={closeLabel}
        onClick={onToggleRight}
        className="zw-header-capsule"
      >
        {capsuleInner(false)}
      </button>
    )
  }

  const triggerBtn = (
    <button
      type="button"
      data-cds="ZhiweiHeaderCapsule"
      data-split-trigger=""
      data-docked="false"
      aria-pressed={usePopover ? undefined : false}
      aria-label={`${summary.headline}，${canDock ? '点击停靠检视台' : '点击查看态势'}`}
      onClick={usePopover ? undefined : onToggleRight}
      className="zw-header-capsule"
    >
      {capsuleInner(true)}
      {hasUnseenContent && summary.unreadCount === 0 && (
        <span
          data-cds="HeaderUnreadBadge"
          aria-hidden="true"
          className="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--cds-clay)]"
        />
      )}
    </button>
  )

  return withPreview(triggerBtn)
}

export interface ZhiweiLiveRunStripProps extends StatusPreviewProps {
  pillHintPath?: string | null
}

export function ZhiweiLiveRunStrip({ pillHintPath, ...preview }: ZhiweiLiveRunStripProps) {
  const { summary, subagents, onSelectArtifact } = preview
  const dotKind = statusKindToDotKind(summary.statusKind)
  const subagentTotal = Object.keys(subagents).length
  const newArtifactCount = summary.unreadCount > 0 ? summary.unreadCount : summary.turnOutputCount

  return (
    <div className="mb-1.5 w-full" data-cds="ZhiweiLiveRunStrip">
      <StatusPopover preview={preview} side="top">
        {(open) => (
          <div className="zw-live-strip" data-open={open ? 'true' : 'false'}>
            <PopoverTrigger
              render={
                <button
                  type="button"
                  data-cds="ZhiweiLiveRunStripTrigger"
                  className="flex flex-1 min-w-0 h-full items-center gap-2 border-0 bg-transparent p-0 text-left cursor-pointer font-[inherit]"
                >
                  <StatusDot kind={dotKind} />
                  <span title={summary.headline} className="truncate min-w-0 text-footnote font-medium text-[var(--cds-text-primary)]">
                    {summary.headline}
                  </span>
                  {summary.totalTodos > 0 && (
                    <span className="shrink-0 text-caption text-[var(--cds-text-secondary)] tabular-nums">
                      {summary.completedTodos}/{summary.totalTodos}
                    </span>
                  )}
                  {subagentTotal > 0 && (
                    <span className="hidden sm:inline shrink-0 text-caption text-[var(--cds-text-tertiary)] tabular-nums">
                      {summary.runningSubagents > 0
                        ? `${summary.runningSubagents} 个子代理运行中`
                        : `${subagentTotal} 个子代理`}
                    </span>
                  )}
                  {newArtifactCount > 0 && (
                    <span className="hidden sm:inline-flex shrink-0 items-center gap-1 text-caption text-[var(--cds-text-tertiary)] tabular-nums">
                      {summary.unreadCount > 0 && (
                        <span aria-hidden="true" className="h-1.5 w-1.5 rounded-full bg-[var(--cds-clay)]" />
                      )}
                      <span>
                        {newArtifactCount} {summary.unreadCount > 0 ? '个新产物' : '个产物'}
                      </span>
                    </span>
                  )}
                  <span className="flex-1 min-w-2" />
                  {open ? (
                    <ChevronDown size={15} aria-hidden="true" className="shrink-0 text-[var(--cds-text-tertiary)]" />
                  ) : (
                    <ChevronUp size={15} aria-hidden="true" className="shrink-0 text-[var(--cds-text-tertiary)]" />
                  )}
                </button>
              }
            />
            {pillHintPath && (
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation()
                  onSelectArtifact(pillHintPath)
                }}
                title={`预览 ${baseName(pillHintPath)}`}
                className="h-5 shrink-0 rounded-full border-0 bg-[var(--cds-tint-interact)] px-2 text-caption font-medium text-[var(--cds-interact-text)] hover:bg-[color-mix(in_srgb,var(--cds-interact)_22%,transparent)] cursor-pointer"
              >
                预览
              </button>
            )}
            {summary.totalTodos > 0 && (
              <span aria-hidden="true" className="zw-cap-bar" style={progressBarStyle(summary)} />
            )}
          </div>
        )}
      </StatusPopover>
    </div>
  )
}
