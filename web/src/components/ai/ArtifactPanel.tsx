// AI 会话右侧单文件产物预览舞台与窄屏抽屉（CDS 4.0 Precision Atelier）：
// - 桌面端贴边分栏（docked=true）全高哑光铺满，顶部 44px 单行顶栏（ArtifactPreviewHeader）+ 按需多标签条 + 非抢占新产物提示；预览时不渲染吸底进度条，顶栏「返回态势」回到检视台
// - 支持 tool_input_delta 内存态实时流式预览（liveWrite），消除落盘前 readAgentFile 404
// - HTML 走 Epitaxy null-origin 隔离沙箱预览，Markdown 走流式渲染（68ch 居中阅读），Edit 走 StreamingDiffViewer，PDF 合并主顶栏，Office/二进制走 ArtifactBinaryFallback
import { useEffect, useRef, useState } from 'react'
import { AlertTriangle, Sparkles, X } from 'lucide-react'
import { copyTextToClipboard } from '../../lib/clipboard'
import {
  CdsButton,
  MermaidDiagram,
  PulseRunningDot,
  SkeletonBlock,
  StreamingDiffViewer,
} from '../ui'
import { useMessage } from '../ui/use-message'
import {
  agentFileRawUrl,
  downloadAgentFile,
  readAgentFile,
  writeAgentFile,
} from '../../api/ai'
import { Markdown } from '../Markdown'
import type { ClassifiedOutputFile } from '../../features/zhiwei/zhiweiHudModel'
import { CodeView } from './CodeView'
import { normalizeWorkspacePath } from './PanelSections'
import type { PanelData } from './PanelSections'
import { ExpandableScreen } from '../motion/ExpandableScreen'
import { ScrollProgress } from '../motion/ScrollProgress'
import { PdfArtifactView } from './PdfArtifactView'
import { ArtifactImgView } from './ArtifactImgView'
import { ArtifactPreviewHeader } from './ArtifactPreviewHeader'
import { ArtifactBinaryFallback } from './ArtifactBinaryFallback'
import {
  HTML_EXT,
  IMG_EXT,
  MD_EXT,
  MERMAID_EXT,
  MONO,
  OFFICE_EXT,
  PDF_EXT,
  baseName,
  langOf,
} from './artifactModel'

/** 写文件类工具（Write/Edit/MultiEdit/NotebookEdit）流式内存缓冲态 */
export interface LiveWriteState {
  path: string
  toolName: string
  content?: string
  oldString?: string
  newString?: string
  streaming: boolean
  /** 写入工具返回失败：缓冲保留，内容没有落盘 */
  failed?: boolean
}

export interface ArtifactPanelProps {
  sessionId: string
  filePath: string | null
  onSelectFile: (path: string, opts?: { byUser?: boolean; edit?: boolean }) => void
  refreshNonce: number
  onFileSaved?: () => void
  onEditingChange?: (editing: boolean) => void
  expanded?: boolean
  onToggleExpand?: () => void
  onClose?: () => void
  panel: PanelData
  /** 当前正在流式写入或刚写入的内存缓冲态（规避文件落盘前 readAgentFile 404） */
  liveWrite?: LiveWriteState | null
  onNavigate?: (href: string) => void
  classifiedOutputs?: ReadonlyArray<ClassifiedOutputFile>
  pendingSwitchNotice?: { path: string; label: string } | null
  onAcceptPendingSwitch?: (path: string) => void
  onDismissPendingSwitch?: () => void
  /** 是否以统一全高贴边哑光分栏停靠（无圆角浮卡外边距与阴影） */
  docked?: boolean
  /** 顶栏「返回态势」切回右侧检视台态势页签；未传时只关闭预览 */
  onOpenSituation?: () => void
}

function EpitaxyIframeBridge({
  sessionId,
  filePath,
  title,
}: {
  sessionId: string
  filePath: string
  title: string
}) {
  const message = useMessage()
  const [src, setSrc] = useState('')
  const [err, setErr] = useState('')

  useEffect(() => {
    let alive = true
    agentFileRawUrl(sessionId, filePath)
      .then((url) => {
        if (alive) setSrc(url)
      })
      .catch((e) => {
        if (alive) setErr((e as Error).message || '沙箱预览鉴权失败')
      })
    return () => {
      alive = false
    }
  }, [sessionId, filePath])

  useEffect(() => {
    const onMessage = (event: MessageEvent<unknown>) => {
      if (event.origin !== 'null') return
      const hasGesture =
        typeof navigator !== 'undefined' && 'userActivation' in navigator
          ? Boolean(navigator.userActivation?.isActive)
          : true
      if (!hasGesture) return
      if (
        event.data &&
        typeof event.data === 'object' &&
        'type' in event.data &&
        event.data.type === 'kubea_epitaxy_action' &&
        'label' in event.data &&
        typeof event.data.label === 'string'
      ) {
        message.info(`已接收沙箱交互指令：${event.data.label}`)
      }
    }
    window.addEventListener('message', onMessage)
    return () => window.removeEventListener('message', onMessage)
  }, [message])

  if (err) {
    return (
      <div style={{ padding: 20, color: 'var(--cds-error)', fontSize: 13, fontWeight: 500 }}>
        加载失败：{err}
      </div>
    )
  }
  if (!src) {
    return (
      <div style={{ padding: 20 }}>
        <SkeletonBlock rows={5} label="正在加载沙箱预览..." />
      </div>
    )
  }

  return (
    <iframe
      sandbox="allow-scripts allow-forms allow-popups allow-modals"
      src={src}
      title={title}
      style={{ width: '100%', height: '100%', border: 'none', display: 'block' }}
    />
  )
}

export function ArtifactPanel({
  sessionId,
  filePath,
  onSelectFile,
  refreshNonce,
  onFileSaved,
  onEditingChange,
  expanded,
  onToggleExpand,
  onClose,
  panel,
  liveWrite,
  onNavigate,
  classifiedOutputs,
  pendingSwitchNotice,
  onAcceptPendingSwitch,
  onDismissPendingSwitch,
  docked,
  onOpenSituation,
}: ArtifactPanelProps) {
  const message = useMessage()
  const [mode, setMode] = useState<'preview' | 'source'>('preview')
  const [localNonce, setLocalNonce] = useState(0)
  const [text, setText] = useState<{
    text: string
    truncated: boolean
    binary: boolean
    size?: number
  } | null>(null)
  const [textErr, setTextErr] = useState('')
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState('')
  const [editTab, setEditTab] = useState<'edit' | 'diff'>('edit')
  const [savingEdit, setSavingEdit] = useState(false)
  const [openTabs, setOpenTabs] = useState<string[]>([])
  const [fullscreen, setFullscreen] = useState(false)
  const [pdfBlobUrl, setPdfBlobUrl] = useState<string | null>(null)
  const scrollBodyRef = useRef<HTMLDivElement | null>(null)

  // 自动打开的产物一旦进入编辑，就按用户主动查看处理，禁止后续交付抢占。
  useEffect(() => {
    if (!editing || !onEditingChange) return
    onEditingChange(true)
    return () => onEditingChange(false)
  }, [editing, onEditingChange])

  // 维护多产物标签页（会话切换时清空，选中新文件时入列，最多保留 6 个）
  const [tabSessionId, setTabSessionId] = useState(sessionId)
  if (tabSessionId !== sessionId) {
    setTabSessionId(sessionId)
    setOpenTabs(filePath ? [filePath] : [])
  } else if (filePath && !openTabs.includes(filePath)) {
    setOpenTabs((prev) => [...prev.slice(-5), filePath])
  }

  const isMermaid = !!filePath && MERMAID_EXT.test(filePath)
  const isHtml = !!filePath && HTML_EXT.test(filePath)
  const isMd = !!filePath && MD_EXT.test(filePath)
  const isImg = !!filePath && IMG_EXT.test(filePath)
  const isPdf = !!filePath && PDF_EXT.test(filePath)
  const isOffice = !!filePath && OFFICE_EXT.test(filePath)

  const normFile = filePath ? normalizeWorkspacePath(filePath) : ''
  const normLive = liveWrite?.path ? normalizeWorkspacePath(liveWrite.path) : ''
  const isLiveForCurrent = Boolean(filePath && liveWrite && normFile === normLive)
  const isLiveStreamingCurrent = Boolean(isLiveForCurrent && liveWrite?.streaming)
  const liveTextContent = isLiveForCurrent ? (liveWrite?.content ?? liveWrite?.newString) : undefined

  const fileKey = `${sessionId}|${filePath ?? ''}`
  const loadKey = `${fileKey}|${refreshNonce}|${localNonce}`

  const [appliedFile, setAppliedFile] = useState(fileKey)
  const fileChanged = appliedFile !== fileKey
  if (fileChanged) {
    setAppliedFile(fileKey)
    setMode('preview')
    setEditing(false)
    setPdfBlobUrl(null)
  }
  const curMode = fileChanged ? 'preview' : mode
  const [appliedLoad, setAppliedLoad] = useState(loadKey)
  if (appliedLoad !== loadKey) {
    setAppliedLoad(loadKey)
    setText(null)
    setTextErr('')
    setPdfBlobUrl(null)
  }

  // 写入工具的结果回来前不读盘，只显示内存缓冲。看到当前文件的流式写入时记下加载键；
  // 写入成功会自增 refreshNonce（手动刷新改 localNonce），加载键变化后只读一次。写入失败不自增，不读盘。
  const [liveHoldKey, setLiveHoldKey] = useState<string | null>(null)
  if (isLiveStreamingCurrent && liveHoldKey !== loadKey) setLiveHoldKey(loadKey)
  const holdDiskRead = isLiveStreamingCurrent || (isLiveForCurrent && liveHoldKey === loadKey)
  // 只在正文显示的是失败的缓冲时提示；已读到磁盘内容时正文就是真实文件。
  const liveWriteFailed = Boolean(isLiveForCurrent && liveWrite?.failed && !text)
  const liveLineCount = liveTextContent ? liveTextContent.split('\n').length : 0
  const needText =
    !!sessionId &&
    !!filePath &&
    !isImg &&
    !isPdf &&
    !isOffice &&
    !(isHtml && curMode === 'preview') &&
    !holdDiskRead

  useEffect(() => {
    if (!needText || !filePath) return
    if (text || textErr) return
    let alive = true
    readAgentFile(sessionId, filePath)
      .then((d) => {
        if (!alive) return
        setText({ text: d.text, truncated: d.truncated, binary: !!d.binary, size: d.size })
      })
      .catch((e) => {
        if (!alive) return
        if (liveTextContent !== undefined) return
        setTextErr((e as Error).message)
      })
    return () => {
      alive = false
    }
  }, [needText, sessionId, filePath, text, textErr, liveTextContent])

  const handleDownloadFile = (targetPath: string) => {
    if (!sessionId || !targetPath) return
    downloadAgentFile(sessionId, targetPath, baseName(targetPath), false).catch((e) =>
      message.error((e as Error).message),
    )
  }

  const doDownloadCurrent = () => {
    if (!filePath) return
    handleDownloadFile(filePath)
  }

  const handleCopyPath = () => {
    if (!filePath) return
    void copyTextToClipboard(filePath).then((ok) => {
      if (ok) message.success('已复制文件路径')
      else message.error('复制文件路径失败')
    })
  }

  const backToOverview = () => {
    onSelectFile('')
  }

  const closeTab = (targetPath: string, e: React.MouseEvent) => {
    e.stopPropagation()
    const next = openTabs.filter((t) => t !== targetPath)
    setOpenTabs(next)
    if (filePath === targetPath) {
      onSelectFile(next[next.length - 1] ?? '', { byUser: true })
    }
  }

  const canEdit =
    !!filePath &&
    !isLiveStreamingCurrent &&
    !isImg &&
    !isPdf &&
    !isOffice &&
    !(isHtml && curMode === 'preview') &&
    !!text &&
    !text.binary &&
    !text.truncated

  const doSaveEdit = async () => {
    if (!filePath) return
    setSavingEdit(true)
    try {
      await writeAgentFile(sessionId, filePath, draft)
      message.success('已保存')
      setEditing(false)
      setLocalNonce((n) => n + 1)
      onFileSaved?.()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSavingEdit(false)
    }
  }

  const currentOutputMeta = filePath
    ? (classifiedOutputs?.find(
        (o) => o.path === filePath || normalizeWorkspacePath(o.path) === normFile,
      ) ??
      panel.outputs.find(
        (o) => o.path === filePath || normalizeWorkspacePath(o.path) === normFile,
      ))
    : undefined

  const [isCompactViewport, setIsCompactViewport] = useState<boolean>(() =>
    typeof window !== 'undefined' ? window.innerWidth < 1024 : false,
  )
  useEffect(() => {
    if (typeof window === 'undefined') return
    const onResize = () => setIsCompactViewport(window.innerWidth < 1024)
    window.addEventListener('resize', onResize, { passive: true })
    return () => window.removeEventListener('resize', onResize)
  }, [])

  const isDesktopFloating = !isCompactViewport && !docked
  const expandFullHeight = Boolean(filePath) || isCompactViewport || Boolean(docked)
  const isDrawerOverview = !filePath && isCompactViewport

  // 产物面板自身即 Surface 2 闭合卡片：Markdown 内嵌平铺并居中锁定 68ch 阅读列宽
  const renderMarkdown = (content: string, streamingNow: boolean) => (
    <div style={{ padding: '20px 24px' }}>
      <div className="mx-auto w-full max-w-[68ch]">
        <Markdown
          text={content}
          streaming={streamingNow}
          embeddedSurface
          onOpenArtifact={(p) => onSelectFile(p, { byUser: true })}
          onNavigate={onNavigate}
          knownWorkspaceFiles={[
            ...new Set([
              ...panel.outputs.map((o) => o.path),
              ...panel.refs.filter((r) => r.clickable !== false).map((r) => r.path),
            ]),
          ]}
        />
      </div>
    </div>
  )

  return (
    <aside
      aria-label="进度与产物面板"
      className="relative w-full h-full max-h-full flex-1 min-h-0 flex flex-col overflow-hidden"
      style={{
        padding: isDesktopFloating && !fullscreen ? '8px 12px 12px 2px' : 0,
        background:
          isDesktopFloating || isDrawerOverview ? 'var(--cds-surface-1)' : 'var(--cds-surface-2)',
      }}
    >
      <ExpandableScreen
        expanded={fullscreen}
        onExpandedChange={setFullscreen}
        ariaLabel="产物全屏专注预览"
      >
        <div
          data-cds="ArtifactPanel"
          className="w-full min-h-0 max-h-full flex flex-col overflow-hidden"
          style={{
            flex: expandFullHeight || fullscreen ? 1 : '0 1 auto',
            padding: isDesktopFloating && !fullscreen ? 1 : 0,
            background: isDrawerOverview ? 'var(--cds-surface-1)' : 'var(--cds-surface-2)',
            borderRadius: isDesktopFloating && !fullscreen ? 12 : 0,
            boxShadow: isDesktopFloating && !fullscreen ? 'var(--cds-panel-shadow)' : 'none',
          }}
        >
          {/* 概览态：窄屏抽屉保留 44px 标题与关闭按钮 */}
          {!filePath ? (
            isCompactViewport ? (
              <div className="h-11 flex-none flex items-center gap-2 px-4 border-b border-[var(--cds-border-subtle)]">
                <span className="text-body font-semibold text-[var(--cds-text-primary)] flex-1 min-w-0 truncate">
                  进度与上下文
                </span>
                {panel.outputs.length > 0 && (
                  <span className="tabular-nums text-footnote text-[var(--cds-text-tertiary)] shrink-0">
                    {panel.outputs.length} 个文件
                  </span>
                )}
                {onClose && (
                  <CdsButton
                    size="icon"
                    variant="ghost"
                    title="收起工作区面板"
                    aria-label="收起工作区面板"
                    icon={<X size={12} aria-hidden="true" />}
                    onClick={onClose}
                    style={{ width: 26, height: 26 }}
                  />
                )}
              </div>
            ) : null
          ) : (
            <>
              <ArtifactPreviewHeader
                filePath={filePath}
                isLiveStreamingCurrent={isLiveStreamingCurrent}
                liveLineCount={liveLineCount}
                showModeToggle={isHtml || isMd || isMermaid}
                mode={curMode}
                onModeChange={setMode}
                editing={editing}
                editTab={editTab}
                onEditTabChange={setEditTab}
                savingEdit={savingEdit}
                canEdit={canEdit}
                onStartEdit={() => {
                  setDraft(text?.text ?? '')
                  setEditTab('edit')
                  setEditing(true)
                }}
                onSaveEdit={() => void doSaveEdit()}
                onCancelEdit={() => setEditing(false)}
                onBack={onOpenSituation ?? backToOverview}
                onDownload={doDownloadCurrent}
                onRefresh={() => setLocalNonce((n) => n + 1)}
                onCopyPath={handleCopyPath}
                fullscreen={fullscreen}
                onToggleFullscreen={() => setFullscreen((v) => !v)}
                expanded={expanded}
                onToggleExpand={onToggleExpand}
                isPdf={isPdf}
                onOpenPdfNewTab={
                  isPdf && pdfBlobUrl
                    ? () => window.open(pdfBlobUrl, '_blank', 'noopener,noreferrer')
                    : undefined
                }
                onClose={onClose}
              />

              {/* 2px 顶部阅读进度轨 */}
              <ScrollProgress containerRef={scrollBodyRef} className="shrink-0" />

              {/* 多产物标签条（打开 >= 2 个文件时展示，锁定 32px 高） */}
              {openTabs.length > 1 && (
                <div className="h-8 flex-none flex items-center gap-1 px-3 border-b border-[var(--cds-border-subtle)] overflow-x-auto">
                  {openTabs.map((tabPath) => {
                    const active = tabPath === filePath
                    const normTab = normalizeWorkspacePath(tabPath)
                    const tabLive = Boolean(
                      liveWrite?.streaming && normalizeWorkspacePath(liveWrite.path) === normTab,
                    )
                    const tabUnread = Boolean(
                      !tabLive &&
                        classifiedOutputs?.some(
                          (o) =>
                            (o.path === tabPath || normalizeWorkspacePath(o.path) === normTab) &&
                            o.unread,
                        ),
                    )
                    return (
                      <div
                        key={tabPath}
                        onClick={() => onSelectFile(tabPath, { byUser: true })}
                        title={tabPath}
                        className="h-[24px] pl-2 pr-1 rounded-[var(--cds-radius-sm)] text-footnote inline-flex items-center gap-1.5 cursor-pointer shrink-0 max-w-[180px]"
                        style={{
                          background: active ? 'var(--cds-surface-3)' : 'transparent',
                          color: active ? 'var(--cds-text-primary)' : 'var(--cds-text-tertiary)',
                          fontFamily: MONO,
                        }}
                      >
                        {tabLive && <PulseRunningDot />}
                        {tabUnread && (
                          <span
                            className="w-1.5 h-1.5 rounded-full bg-[var(--cds-clay)] shrink-0"
                            aria-hidden="true"
                          />
                        )}
                        <span className="truncate">{baseName(tabPath)}</span>
                        <button
                          type="button"
                          aria-label={`关闭标签 ${baseName(tabPath)}`}
                          title="关闭标签"
                          disabled={editing && active}
                          onClick={(e) => closeTab(tabPath, e)}
                          className="w-[18px] h-[18px] p-0 border-0 rounded-[var(--cds-radius-xs)] bg-transparent text-[var(--cds-text-tertiary)] inline-flex items-center justify-center cursor-pointer"
                        >
                          <X size={10} aria-hidden="true" />
                        </button>
                      </div>
                    )
                  })}
                </div>
              )}

              {liveWriteFailed && (
                <div
                  data-cds="LiveWriteFailedNotice"
                  role="status"
                  className="h-8 flex items-center gap-1.5 px-3 bg-[var(--cds-tint-warning)] border-b border-[var(--cds-border-subtle)] text-footnote text-[var(--cds-text-primary)] shrink-0"
                >
                  <AlertTriangle size={13} className="text-[var(--cds-warning)] shrink-0" aria-hidden="true" />
                  <span className="truncate">本次写入未成功，以下内容未落盘</span>
                </div>
              )}

              {/* 非抢占新产物提示条（单行 32px，用户正在查看其他手动文件时提醒而非强行跳转） */}
              {pendingSwitchNotice && (
                <div
                  data-cds="PendingSwitchNotice"
                  className="h-8 flex items-center justify-between gap-2 px-3 bg-[var(--cds-tint-brand)] border-b border-[var(--cds-border-subtle)] text-footnote shrink-0"
                >
                  <div className="flex items-center gap-1.5 min-w-0 flex-1 text-[var(--cds-text-primary)]">
                    <Sparkles
                      size={13}
                      className="text-[var(--cds-clay)] shrink-0"
                      aria-hidden="true"
                    />
                    <span className="truncate">已生成新产物 {pendingSwitchNotice.label}</span>
                  </div>
                  <div className="flex items-center gap-1 shrink-0">
                    <CdsButton
                      size="xs"
                      variant="tinted"
                      onClick={() => onAcceptPendingSwitch?.(pendingSwitchNotice.path)}
                    >
                      切换预览
                    </CdsButton>
                    <button
                      type="button"
                      aria-label="关闭新产物切换提示"
                      title="关闭提示"
                      onClick={() => onDismissPendingSwitch?.()}
                      className="inline-flex items-center justify-center w-6 h-6 border-0 rounded-[var(--cds-radius-xs)] bg-transparent text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-primary)] hover:bg-[var(--cds-alpha-2)] cursor-pointer"
                    >
                      <X size={12} aria-hidden="true" />
                    </button>
                  </div>
                </div>
              )}
            </>
          )}

          {/* 主内容区：文件预览态铺满滚动，未选文件展示简洁概览 */}
          <div
            ref={scrollBodyRef}
            className={expandFullHeight || fullscreen ? 'cds-scroll-mask-y' : undefined}
            style={{
              flex: expandFullHeight || fullscreen ? 1 : '0 1 auto',
              minHeight: 0,
              overflowY: 'auto',
            }}
          >
            {!filePath ? (
              <div className="p-4 flex flex-col gap-3">
                {panel.outputs.length > 0 ? (
                  <div className="flex flex-col gap-1.5">
                    <div className="text-caption font-semibold text-[var(--cds-text-tertiary)]">
                      产出文件 ({panel.outputs.length})
                    </div>
                    {panel.outputs.map((item) => (
                      <button
                        key={item.path}
                        type="button"
                        onClick={() => onSelectFile(item.path, { byUser: true })}
                        className="flex items-center justify-between gap-2 rounded-[8px] border-0 bg-[var(--cds-surface-3)] px-3 py-2 text-left text-footnote text-[var(--cds-text-primary)] hover:bg-[var(--cds-surface-4)] cursor-pointer"
                      >
                        <span className="truncate font-mono">{item.path}</span>
                        <span className="shrink-0 text-caption text-[var(--cds-text-tertiary)]">
                          预览
                        </span>
                      </button>
                    ))}
                  </div>
                ) : (
                  <div className="py-10 text-center text-footnote text-[var(--cds-text-tertiary)]">
                    选择本轮或历史产物以在此预览
                  </div>
                )}
              </div>
            ) : editing ? (
              editTab === 'diff' ? (
                <div style={{ padding: 12 }}>
                  <StreamingDiffViewer
                    filename={baseName(filePath)}
                    language={langOf(filePath)}
                    oldText={text?.text ?? ''}
                    newText={draft}
                    maxHeight="calc(100vh - 180px)"
                  />
                </div>
              ) : (
                <textarea
                  autoFocus
                  data-cds-bare-input=""
                  spellCheck={false}
                  value={draft}
                  onChange={(e) => setDraft(e.target.value)}
                  style={{
                    width: '100%',
                    height: '100%',
                    display: 'block',
                    border: 'none',
                    outline: 'none',
                    boxShadow: 'none',
                    resize: 'none',
                    padding: '12px 14px',
                    fontFamily: MONO,
                    fontSize: 13,
                    lineHeight: 1.7,
                    background: 'var(--cds-surface-2)',
                    color: 'var(--cds-text-primary)',
                  }}
                />
              )
            ) : isLiveStreamingCurrent || (!text && liveTextContent !== undefined) ? (
              liveWrite?.toolName === 'Edit' || liveWrite?.toolName === 'MultiEdit' ? (
                <div style={{ padding: 12 }}>
                  <StreamingDiffViewer
                    filename={baseName(filePath)}
                    language={langOf(filePath)}
                    oldText={liveWrite.oldString ?? text?.text ?? ''}
                    newText={liveWrite.newString ?? liveWrite.content ?? ''}
                    maxHeight="calc(100vh - 180px)"
                  />
                </div>
              ) : isMd && curMode === 'preview' ? (
                renderMarkdown(liveTextContent ?? '', isLiveStreamingCurrent)
              ) : (
                <div>
                  {isHtml && curMode === 'preview' && (
                    <div
                      style={{
                        padding: '6px 12px',
                        fontSize: 12,
                        color: 'var(--cds-text-primary)',
                        background: 'var(--cds-clay-muted)',
                        borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
                      }}
                    >
                      正在流式生成 HTML 源码，文件写入落盘后将自动切换至交互式沙箱预览...
                    </div>
                  )}
                  <CodeView
                    code={liveTextContent ?? ''}
                    lang={langOf(filePath)}
                    filename={baseName(filePath)}
                  />
                </div>
              )
            ) : isImg ? (
              <ArtifactImgView key={loadKey} sessionId={sessionId} path={filePath} />
            ) : isPdf ? (
              <PdfArtifactView
                key={loadKey}
                sessionId={sessionId}
                path={filePath}
                onDownload={doDownloadCurrent}
                hideToolbar
                onBlobUrlReady={setPdfBlobUrl}
              />
            ) : isOffice ? (
              <ArtifactBinaryFallback
                filePath={filePath}
                size={currentOutputMeta?.size}
                mtime={currentOutputMeta?.mtime}
                disabled={isLiveStreamingCurrent}
                onDownload={doDownloadCurrent}
              />
            ) : isHtml && curMode === 'preview' ? (
              <EpitaxyIframeBridge
                key={loadKey}
                sessionId={sessionId}
                filePath={filePath}
                title={filePath}
              />
            ) : textErr ? (
              <div style={{ padding: 20, color: 'var(--cds-error)', fontSize: 13, fontWeight: 500 }}>
                加载失败：{textErr}
              </div>
            ) : !text ? (
              <div style={{ padding: 20 }}>
                <SkeletonBlock rows={6} label="正在读取文件内容..." />
              </div>
            ) : text.binary ? (
              <ArtifactBinaryFallback
                filePath={filePath}
                size={currentOutputMeta?.size ?? text.size}
                mtime={currentOutputMeta?.mtime}
                disabled={isLiveStreamingCurrent}
                onDownload={doDownloadCurrent}
              />
            ) : isMermaid && curMode === 'preview' ? (
              <div style={{ padding: '14px 16px' }}>
                <MermaidDiagram code={text.text} title={baseName(filePath)} />
              </div>
            ) : isMd && curMode === 'preview' ? (
              renderMarkdown(text.text, false)
            ) : (
              <CodeView
                code={text.text}
                lang={langOf(filePath)}
                filename={baseName(filePath)}
                truncated={text.truncated}
              />
            )}
          </div>

        </div>
      </ExpandableScreen>
    </aside>
  )
}
