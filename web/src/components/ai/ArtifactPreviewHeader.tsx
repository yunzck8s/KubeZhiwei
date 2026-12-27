// 产物预览舞台锁定单行 44px 顶栏（与 ZhiweiHeader 水平齐平，高频操作外露、低频操作收口至「···」菜单）
import {
  ArrowLeft,
  ArrowLeftRight,
  Copy,
  Download,
  ExternalLink,
  Maximize2,
  Minimize2,
  MoreHorizontal,
  Pencil,
  RefreshCw,
  X,
} from 'lucide-react'
import { CdsButton, PulseRunningDot, SegmentedControl } from '../ui'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '../ui/dropdown-menu'
import { ArtifactIcon } from './ArtifactIcon'
import { MONO, baseName, getArtifactIconTone, getArtifactSemanticKind } from './artifactModel'

export interface ArtifactPreviewHeaderProps {
  filePath: string
  isLiveStreamingCurrent: boolean
  liveLineCount: number
  showModeToggle: boolean
  mode: 'preview' | 'source'
  onModeChange: (mode: 'preview' | 'source') => void
  editing: boolean
  editTab: 'edit' | 'diff'
  onEditTabChange: (tab: 'edit' | 'diff') => void
  savingEdit: boolean
  canEdit: boolean
  onStartEdit: () => void
  onSaveEdit: () => void
  onCancelEdit: () => void
  onBack: () => void
  onDownload: () => void
  onRefresh: () => void
  onCopyPath: () => void
  fullscreen: boolean
  onToggleFullscreen: () => void
  expanded?: boolean
  onToggleExpand?: () => void
  isPdf?: boolean
  onOpenPdfNewTab?: () => void
  onClose?: () => void
}

export function ArtifactPreviewHeader({
  filePath,
  isLiveStreamingCurrent,
  liveLineCount,
  showModeToggle,
  mode,
  onModeChange,
  editing,
  editTab,
  onEditTabChange,
  savingEdit,
  canEdit,
  onStartEdit,
  onSaveEdit,
  onCancelEdit,
  onBack,
  onDownload,
  onRefresh,
  onCopyPath,
  fullscreen,
  onToggleFullscreen,
  expanded,
  onToggleExpand,
  isPdf,
  onOpenPdfNewTab,
  onClose,
}: ArtifactPreviewHeaderProps) {
  const kind = getArtifactSemanticKind(filePath)
  const liveLabel = liveLineCount > 0 ? `写入中 · ${liveLineCount} 行` : '写入中'

  return (
    <div
      data-cds="ArtifactPreviewHeader"
      className="@container h-11 flex-none flex items-center flex-nowrap gap-1 px-2 border-b border-[var(--cds-border-subtle)] bg-[var(--cds-surface-2)] min-w-0"
    >
      <div className="flex items-center flex-nowrap gap-1 min-w-0 flex-1">
        <CdsButton
          size="xs"
          variant="ghost"
          icon={<ArrowLeft size={13} aria-hidden="true" />}
          title="返回态势"
          aria-label="返回态势"
          onClick={onBack}
          className="shrink-0 @max-[440px]:gap-0 @max-[440px]:px-1.5"
        >
          <span className="hidden @min-[440px]:inline">态势</span>
        </CdsButton>

        <span
          className="hidden shrink-0 @min-[440px]:inline-flex"
          style={{ color: getArtifactIconTone(kind).color }}
        >
          <ArtifactIcon kind={kind} size={14} />
        </span>

        <span
          title={filePath}
          className="min-w-0 truncate text-body font-medium text-[var(--cds-text-primary)]"
          style={{ fontFamily: MONO }}
        >
          {baseName(filePath)}
        </span>

        {isLiveStreamingCurrent && (
          <span
            title={liveLabel}
            className="tabular-nums inline-flex items-center gap-1.5 rounded-full text-caption font-medium text-[var(--cds-text-primary)] shrink-0 whitespace-nowrap @min-[380px]:px-2 @min-[380px]:py-0.5 @min-[380px]:bg-[var(--cds-clay-muted)]"
          >
            <PulseRunningDot />
            <span className="sr-only @min-[380px]:not-sr-only">
              写入中
              {liveLineCount > 0 && <span className="@max-[500px]:sr-only"> · {liveLineCount} 行</span>}
            </span>
          </span>
        )}
      </div>

      <div className="flex items-center flex-nowrap gap-1 shrink-0 @max-[320px]:gap-0 @max-[320px]:[&>button[data-size=icon]]:size-[var(--cds-h-control--xs)]">
        {editing ? (
          <>
            <SegmentedControl<'edit' | 'diff'>
              size="sm"
              aria-label="编辑与对比视图"
              value={editTab}
              onChange={onEditTabChange}
              options={[
                { label: '编辑', value: 'edit' },
                { label: 'Diff', value: 'diff' },
              ]}
            />
            <CdsButton
              size="xs"
              variant="primary"
              loading={savingEdit}
              onClick={onSaveEdit}
              style={{ boxShadow: 'none' }}
            >
              保存
            </CdsButton>
            <CdsButton size="xs" variant="ghost" onClick={onCancelEdit}>
              取消
            </CdsButton>
          </>
        ) : (
          <>
            {showModeToggle && (
              <SegmentedControl<'preview' | 'source'>
                size="sm"
                aria-label="预览与源码切换"
                value={mode}
                onChange={onModeChange}
                options={[
                  { label: '预览', value: 'preview' },
                  { label: '源码', value: 'source' },
                ]}
              />
            )}

            <CdsButton
              size="icon"
              variant="ghost"
              icon={<Download size={14} aria-hidden="true" />}
              disabled={isLiveStreamingCurrent}
              title="下载文件"
              aria-label="下载文件"
              onClick={onDownload}
            />

            <CdsButton
              size="icon"
              variant="ghost"
              title={fullscreen ? '退出全屏专注预览' : '全屏专注预览'}
              aria-label={fullscreen ? '退出全屏专注预览' : '全屏专注预览'}
              icon={
                fullscreen ? (
                  <Minimize2 size={14} aria-hidden="true" />
                ) : (
                  <Maximize2 size={14} aria-hidden="true" />
                )
              }
              onClick={onToggleFullscreen}
            />

            <DropdownMenu>
              <DropdownMenuTrigger
                render={
                  <CdsButton
                    size="icon"
                    variant="ghost"
                    title="更多操作"
                    aria-label="更多操作"
                    icon={<MoreHorizontal size={14} aria-hidden="true" />}
                  />
                }
              />
              <DropdownMenuContent align="end" sideOffset={4} className="min-w-[148px]">
                {canEdit && (
                  <DropdownMenuItem onClick={onStartEdit}>
                    <Pencil size={13} aria-hidden="true" />
                    <span>编辑</span>
                  </DropdownMenuItem>
                )}
                <DropdownMenuItem onClick={onCopyPath}>
                  <Copy size={13} aria-hidden="true" />
                  <span>复制路径</span>
                </DropdownMenuItem>
                <DropdownMenuItem disabled={isLiveStreamingCurrent} onClick={onRefresh}>
                  <RefreshCw size={13} aria-hidden="true" />
                  <span>刷新</span>
                </DropdownMenuItem>
                {onToggleExpand && (
                  <DropdownMenuItem onClick={onToggleExpand}>
                    <ArrowLeftRight size={13} aria-hidden="true" />
                    <span>{expanded ? '还原' : '加宽'}</span>
                  </DropdownMenuItem>
                )}
                {isPdf && onOpenPdfNewTab && (
                  <>
                    <DropdownMenuSeparator />
                    <DropdownMenuItem onClick={onOpenPdfNewTab}>
                      <ExternalLink size={13} aria-hidden="true" />
                      <span>新窗口打开</span>
                    </DropdownMenuItem>
                  </>
                )}
              </DropdownMenuContent>
            </DropdownMenu>

            {onClose && (
              <CdsButton
                size="icon"
                variant="ghost"
                title="收起工作区面板"
                aria-label="收起工作区面板"
                icon={<X size={14} aria-hidden="true" />}
                onClick={onClose}
              />
            )}
          </>
        )}
      </div>
    </div>
  )
}
