// 3.1 会话气泡套件与排版规范 (ChatMessageBubbles) · Open Claude UI (CDS 2.0)
// UserMessageBubble: 支持附件磁贴行、长代码块 (>8 行) 结构化折叠提取、>300px 长消息自动折叠、复制/重新编辑工具栏（兼容触屏）。
// AssistantMessageBubble: 零边框画布、20×20 陶土橙 ✦ 徽标 + 知微助手与模型标识、流式期间底部动态品牌加载前锋、完成后原位切换为复制/重试操作栏。
import React, { useEffect, useMemo, useRef, useState } from 'react'
import { Check, ChevronDown, ChevronUp, Copy, Pencil, RotateCw } from 'lucide-react'
import { fetchAgentFileBlob } from '../../api/ai'
import type { ChatUsage } from '../../api/ai'
import { copyTextToClipboard } from '../../lib/clipboard'
import { useZhiweiClock } from '../../lib/zhiweiClock'
import { BrandAnimatedLogo } from '../BrandLogo'
import { AttachmentCard, CdsButton, isImageAttachmentName, useMediaLightbox } from '../ui'
import type { AttachmentCategory, MediaLightboxItem } from '../ui'
import { MessageMetricsFooter } from './MessageMetricsFooter'

export interface UserAttachmentMeta {
  name: string
  size?: string
  badge?: string
  category?: AttachmentCategory
  path?: string
  layout?: 'tile' | 'chip'
}

export interface ExtractedCodeSnippet {
  id: string
  lang: string
  title: string
  lineCount: number
  code: string
}

/**
 * 解析消息文本头部注入的 `[激活技能: ...]`、`[引用上下文: ...]`、`[已上传附件: ...]` 元信息，
 * 并自动提取正文中超过 8 行的长围栏代码块为结构化 AttachmentCard 片段。
 */
// eslint-disable-next-line react-refresh/only-export-components
export function parseUserMessageRichContent(rawText: string): {
  cleanText: string
  displayProse: string
  skills: string[]
  mentions: { kind: string; value: string }[]
  uploadedFiles: string[]
  codeSnippets: ExtractedCodeSnippet[]
} {
  let rest = rawText.replace(/\r\n/g, '\n')
  const skills: string[] = []
  const mentions: { kind: string; value: string }[] = []
  const uploadedFiles: string[] = []

  const skillMatch = rest.match(/^\[激活技能:\s*([^\]]+)\]\s*\n*/)
  if (skillMatch) {
    skills.push(
      ...skillMatch[1]
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean),
    )
    rest = rest.slice(skillMatch[0].length)
  }

  const mentionMatch = rest.match(/^\[引用上下文:\s*([^\]]+)\]\s*\n*/)
  if (mentionMatch) {
    for (const part of mentionMatch[1].split(',').map((s) => s.trim()).filter(Boolean)) {
      const idx = part.indexOf(':')
      if (idx > 0) {
        mentions.push({ kind: part.slice(0, idx), value: part.slice(idx + 1) })
      } else {
        mentions.push({ kind: 'ref', value: part })
      }
    }
    rest = rest.slice(mentionMatch[0].length)
  }

  const uploadMatch = rest.match(/\n*\[已上传附件至工作区：([^\]]+)\]\s*$/)
  if (uploadMatch) {
    uploadedFiles.push(
      ...uploadMatch[1]
        .split(/[,，]/)
        .map((s) => s.trim())
        .filter(Boolean),
    )
    rest = rest.slice(0, rest.length - uploadMatch[0].length)
  }

  const cleanText = rest.trim() || rawText
  const codeSnippets: ExtractedCodeSnippet[] = []
  let prose = cleanText

  if (!cleanText.trimStart().startsWith('!')) {
    let snippetIdx = 0
    prose = cleanText
      .replace(/```([a-zA-Z0-9_.+-]*)[ \t]*\n([\s\S]*?)```/g, (full, langRaw: string, body: string) => {
        const trimmedBody = body.replace(/\n$/, '')
        const lines = trimmedBody.split('\n')
        if (lines.length <= 8) return full
        snippetIdx += 1
        const lang = (langRaw || 'code').toLowerCase()
        const firstLine = lines.find((l) => l.trim().length > 0)?.trim() ?? `代码片段 #${snippetIdx}`
        const title = firstLine.length > 28 ? `${firstLine.slice(0, 28)}…` : firstLine
        codeSnippets.push({
          id: `snip-${snippetIdx}`,
          lang,
          title,
          lineCount: lines.length,
          code: trimmedBody,
        })
        return ''
      })
      .replace(/\n{3,}/g, '\n\n')
      .trim()
  }

  return {
    cleanText,
    displayProse: prose || (codeSnippets.length > 0 ? `已附带 ${codeSnippets.length} 段长代码/日志片段` : cleanText),
    skills,
    mentions,
    uploadedFiles,
    codeSnippets,
  }
}

function UserFileAttachmentTile({
  filePath,
  sessionId,
  index,
  uploadedFiles,
  openLightbox,
  onOpenArtifact,
}: {
  filePath: string
  sessionId?: string
  index: number
  uploadedFiles: string[]
  openLightbox: (items: MediaLightboxItem[], index?: number) => void
  onOpenArtifact?: (path: string) => void
}) {
  const base = filePath.split('/').pop() ?? filePath
  const isImg = isImageAttachmentName(base)
  const imgKey = isImg && sessionId ? `${sessionId}\0${filePath}` : ''
  const [prevImgKey, setPrevImgKey] = useState(imgKey)
  const [previewUrl, setPreviewUrl] = useState<string | undefined>(undefined)

  if (prevImgKey !== imgKey) {
    setPrevImgKey(imgKey)
    setPreviewUrl(undefined)
  }

  useEffect(() => {
    if (!isImg || !sessionId) return
    let alive = true
    let objUrl = ''
    fetchAgentFileBlob(sessionId, filePath)
      .then((blob) => {
        if (!alive) return
        objUrl = URL.createObjectURL(blob)
        setPreviewUrl(objUrl)
      })
      .catch(() => {
        if (alive) setPreviewUrl(undefined)
      })
    return () => {
      alive = false
      if (objUrl) URL.revokeObjectURL(objUrl)
    }
  }, [isImg, sessionId, filePath])

  return (
    <AttachmentCard
      name={base}
      previewUrl={previewUrl}
      layout="tile"
      index={index}
      onClick={
        isImg && sessionId
          ? () => {
              const imgPaths = uploadedFiles.filter((p) => isImageAttachmentName(p.split('/').pop() ?? p))
              if (imgPaths.length === 0) return
              const gIdx = Math.max(0, imgPaths.indexOf(filePath))
              openLightbox(
                imgPaths.map((p) => {
                  const b = p.split('/').pop() ?? p
                  return {
                    alt: b,
                    title: b,
                    loadSrc: async () => URL.createObjectURL(await fetchAgentFileBlob(sessionId, p)),
                  }
                }),
                gIdx,
              )
            }
          : onOpenArtifact
            ? () => onOpenArtifact(filePath)
            : undefined
      }
    />
  )
}

export function UserMessageBubble({
  text,
  sessionId,
  onEditResend,
  onOpenArtifact,
  collapseThreshold = 300,
}: {
  text: string
  sessionId?: string
  onEditResend?: (cleanText: string) => void
  onOpenArtifact?: (path: string) => void
  collapseThreshold?: number
}) {
  const { openLightbox } = useMediaLightbox()
  const [hovered, setHovered] = useState(false)
  const [copied, setCopied] = useState(false)
  const [expanded, setExpanded] = useState(false)
  const [isOverflowing, setIsOverflowing] = useState(false)
  const [activeSnippetId, setActiveSnippetId] = useState<string | null>(null)
  const contentRef = useRef<HTMLDivElement | null>(null)

  const { cleanText, displayProse, skills, mentions, uploadedFiles, codeSnippets } = useMemo(
    () => parseUserMessageRichContent(text),
    [text],
  )
  const trimmedClean = cleanText.trimStart()
  const isShellCommand = trimmedClean.startsWith('!') && trimmedClean.slice(1).trim().length > 0
  const shellCommandText = isShellCommand ? trimmedClean.slice(1).trim() : displayProse

  useEffect(() => {
    const el = contentRef.current
    if (!el) return
    const check = () => {
      setIsOverflowing(el.scrollHeight > collapseThreshold + 24)
    }
    check()
    const ro = new ResizeObserver(check)
    ro.observe(el)
    return () => ro.disconnect()
  }, [displayProse, collapseThreshold])

  const handleCopy = async () => {
    const ok = await copyTextToClipboard(cleanText)
    if (ok) {
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    }
  }

  const collapsed = isOverflowing && !expanded
  const activeSnippet = codeSnippets.find((s) => s.id === activeSnippetId) ?? null

  return (
    <div
      className="ai-hover-host"
      data-cds="UserMessage"
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      style={{
        display: 'flex',
        flexDirection: 'column',
        alignItems: 'flex-end',
        margin: 'var(--chat-turn-gap, 15px) 0 8px',
      }}
    >
      {/* 随附上传文件磁贴行 */}
      {uploadedFiles.length > 0 && (
        <div
          data-cds="MessageAttachments"
          style={{
            display: 'flex',
            flexWrap: 'wrap',
            justifyContent: 'flex-end',
            gap: 8,
            maxWidth: '88%',
            marginBottom: 8,
          }}
        >
          {uploadedFiles.map((f, idx) => (
            <UserFileAttachmentTile
              key={f}
              filePath={f}
              sessionId={sessionId}
              index={idx}
              uploadedFiles={uploadedFiles}
              openLightbox={openLightbox}
              onOpenArtifact={onOpenArtifact}
            />
          ))}
        </div>
      )}

      {/* 随附技能、@ 上下文胶囊与长代码块结构化卡片行 */}
      {(skills.length > 0 || mentions.length > 0 || codeSnippets.length > 0) && (
        <div
          style={{
            display: 'flex',
            flexWrap: 'wrap',
            justifyContent: 'flex-end',
            gap: 6,
            maxWidth: '88%',
            marginBottom: 6,
          }}
        >
          {skills.map((sk, idx) => (
            <AttachmentCard key={`sk-${sk}`} name={`/${sk}`} category="skill" badge="SKILL" layout="chip" index={idx} />
          ))}
          {mentions.map((m, idx) => (
            <AttachmentCard
              key={`m-${m.kind}-${m.value}`}
              name={m.value}
              category={m.kind === 'file' ? 'code' : 'k8s'}
              badge={m.kind.toUpperCase()}
              layout="chip"
              index={skills.length + idx}
              onClick={m.kind === 'file' && onOpenArtifact ? () => onOpenArtifact(m.value) : undefined}
            />
          ))}
          {codeSnippets.map((snip, idx) => (
            <AttachmentCard
              key={snip.id}
              name={snip.title}
              size={`${snip.lineCount} 行`}
              category="code"
              badge={snip.lang.toUpperCase().slice(0, 6)}
              layout="chip"
              index={skills.length + mentions.length + idx}
              onClick={() => setActiveSnippetId((prev) => (prev === snip.id ? null : snip.id))}
            />
          ))}
        </div>
      )}

      {/* 长代码块点击展开预览区 */}
      <div className="cds-grid-collapse" data-open={activeSnippet ? 'true' : 'false'} style={{ width: '88%' }}>
        <div className="cds-grid-collapse-inner">
          {activeSnippet && (
            <div
              className="cds-sandbox"
              style={{
                marginBottom: 6,
                padding: '8px 12px',
                borderRadius: 10,
                background: 'var(--cds-surface-0)',
                boxShadow: 'var(--cds-sandbox-shadow)',
              }}
            >
              <div
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  marginBottom: 6,
                  fontSize: 12,
                  color: 'var(--cds-text-tertiary)',
                }}
              >
                <span className="tabular-nums">
                  {activeSnippet.lang.toUpperCase()} · {activeSnippet.lineCount} 行
                </span>
                <CdsButton
                  size="xs"
                  variant="ghost"
                  icon={<ChevronUp size={11} />}
                  onClick={() => setActiveSnippetId(null)}
                  style={{ fontSize: 12 }}
                >
                  收起代码
                </CdsButton>
              </div>
              <pre
                style={{
                  margin: 0,
                  fontFamily: 'var(--cds-font-mono)', // taste-skill-ignore: literal code snippet
                  fontSize: 12,
                  color: 'var(--cds-text-secondary)',
                  whiteSpace: 'pre-wrap',
                  wordBreak: 'break-all',
                  maxHeight: 220,
                  overflowY: 'auto',
                }}
              >
                {activeSnippet.code}
              </pre>
            </div>
          )}
        </div>
      </div>

      {/* 气泡本体 */}
      <div
        className={isShellCommand ? undefined : 'zw-user-bubble'}
        style={{
          position: 'relative',
          maxWidth: '88%',
          background: isShellCommand ? 'var(--cds-surface-0)' : undefined,
          color: 'var(--cds-text-primary)',
          padding: isShellCommand ? '9px 14px' : '10px 16px',
          borderRadius: isShellCommand ? 10 : undefined,
          boxShadow: isShellCommand ? 'var(--cds-sandbox-shadow)' : undefined,
          fontSize: isShellCommand ? 13 : 14,
          lineHeight: isShellCommand ? '20px' : '22px',
          fontFamily: isShellCommand ? 'var(--cds-font-mono)' : undefined, // taste-skill-ignore: shell command literal
          fontWeight: 'var(--cds-wght-regular)',
        }}
      >
        {isShellCommand && (
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, marginBottom: 4 }}>
            <span
              style={{
                fontSize: 11,
                fontWeight: 'var(--cds-wght-semibold, 580)',
                color: 'var(--cds-text-secondary)',
                background: 'var(--cds-surface-3)',
                padding: '0 6px',
                borderRadius: 4,
              }}
            >
              SHELL
            </span>
            <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>工作区直连终端</span>
          </div>
        )}
        <div
          ref={contentRef}
          style={{
            maxHeight: collapsed ? collapseThreshold : undefined,
            overflow: collapsed ? 'hidden' : 'visible',
            whiteSpace: 'pre-wrap',
            wordBreak: 'break-word',
            transition: 'max-height var(--cds-dur-base) var(--cds-ease-expand)',
          }}
        >
          {isShellCommand ? `$ ${shellCommandText}` : displayProse}
        </div>

        {isOverflowing && (
          <div
            style={{
              display: 'flex',
              justifyContent: 'center',
              marginTop: 8,
              paddingTop: 6,
              borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            }}
          >
            <CdsButton
              size="xs"
              variant="ghost"
              icon={expanded ? <ChevronUp size={11} /> : <ChevronDown size={11} />}
              onClick={() => setExpanded((v) => !v)}
              style={{ fontSize: 12 }}
            >
              {expanded ? '收起长消息' : '展开全部'}
            </CdsButton>
          </div>
        )}
      </div>

      {/* 底部操作栏（桌面悬停显现，触屏常驻可达） */}
      <div
        className="ai-hover-actions"
        data-visible={hovered || copied ? 'true' : undefined}
        style={{
          display: 'flex',
          alignItems: 'center',
          gap: 4,
          height: 24,
          marginTop: 4,
        }}
      >
        <CdsButton
          size="xs"
          variant="ghost"
          onClick={() => void handleCopy()}
          title="复制内容"
          style={{ fontSize: 13 }}
          icon={
            copied ? (
              <Check size={11} style={{ color: 'var(--cds-success)' }} />
            ) : (
              <Copy size={11} />
            )
          }
        >
          {copied ? '已复制' : '复制'}
        </CdsButton>
        {onEditResend && (
          <CdsButton
            size="xs"
            variant="ghost"
            onClick={() => onEditResend(cleanText)}
            title="填入输入框重新编辑"
            style={{ fontSize: 13 }}
            icon={<Pencil size={11} />}
          >
            重新编辑
          </CdsButton>
        )}
      </div>
    </div>
  )
}

function fmtStreamElapsed(sec: number): string {
  if (sec < 60) return `${sec}s`
  return `${Math.floor(sec / 60)}m${sec % 60}s`
}

function StreamingElapsed({ since }: { since?: number }) {
  const [fallbackStart] = useState(() => Date.now())
  const nowMs = useZhiweiClock(true, 1000)
  const origin = since ?? fallbackStart
  const sec = Math.max(0, Math.floor((nowMs - origin) / 1000))
  return <span className="tabular-nums">{fmtStreamElapsed(sec)}</span>
}

export function AssistantMessageBubble({
  assistantLabel = '知微助手',
  meta,
  streaming,
  streamingStatus,
  streamingStateKey,
  streamingSince,
  rawMarkdown,
  headerSlot,
  durationMs,
  durationApiMs,
  ttftMs,
  decodeDurationMs,
  tokensPerSec,
  usage,
  costUSD,
  costStatus,
  costIncomplete,
  unpricedSteps,
  writeFailedSteps,
  costsByCurrency,
  onRetry,
  actionBarSlot,
  children,
}: {
  assistantLabel?: string
  meta?: string
  streaming?: boolean
  streamingStatus?: string
  streamingStateKey?: string
  streamingSince?: number
  rawMarkdown?: string
  headerSlot?: React.ReactNode
  durationMs?: number
  durationApiMs?: number
  ttftMs?: number
  decodeDurationMs?: number
  tokensPerSec?: number
  usage?: ChatUsage
  costUSD?: number
  costStatus?: string
  costIncomplete?: boolean
  unpricedSteps?: number
  writeFailedSteps?: number
  costsByCurrency?: Record<string, number>
  onRetry?: () => void
  actionBarSlot?: React.ReactNode
  children: React.ReactNode
}) {
  const [hovered, setHovered] = useState(false)
  const [copied, setCopied] = useState(false)

  const handleCopy = async () => {
    if (!rawMarkdown) return
    const ok = await copyTextToClipboard(rawMarkdown)
    if (ok) {
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    }
  }

  const hasContent = Boolean(rawMarkdown && rawMarkdown.trim().length > 0)
  const statusKey = streamingStateKey || streamingStatus || 'streaming'

  return (
    <div
      className="ai-hover-host"
      data-cds="AssistantMessage"
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      style={{
        margin: '12px 0 20px',
        padding: '2px 0',
      }}
    >
      {/* 头部：柔光陶土 ✦ 徽标 + 助手名称与模型元信息 */}
      <div className="zw-prose-measure" style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 8, flexWrap: 'wrap' }}>
        <span aria-hidden="true" className="zw-assistant-avatar" data-streaming={streaming ? 'true' : undefined}>
          ✦
        </span>
        <span style={{ fontSize: 13, fontWeight: 'var(--cds-wght-semibold, 580)', color: 'var(--cds-text-primary)' }}>
          {assistantLabel}
        </span>
        {meta && (
          <span
            className="tabular-nums"
            style={{
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
            }}
          >
            · {meta}
          </span>
        )}
      </div>

      {/* 顶部同位实时过程时间轴与思考折叠插槽 */}
      {headerSlot}

      {/* 正文画布 */}
      <div className="chat-md assistant-prose-body">{children}</div>

      {/* 流式输出加载前锋（动态品牌标志 + 实时阶段文案与秒表，完成后原位交接给下方操作栏） */}
      {streaming && (
        <div
          data-cds="AssistantStreamingLoader"
          role="status"
          aria-live="polite"
          className="zw-prose-measure"
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 9,
            height: 24,
            marginTop: hasContent ? 8 : 4,
          }}
        >
          <BrandAnimatedLogo variant="loader" height={16} />
          <span
            key={statusKey}
            className="timeline-status-enter-quiet"
            style={{
              fontSize: 12,
              fontWeight: 'var(--cds-wght-medium, 500)',
              color: 'var(--cds-text-tertiary)',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            {streamingStatus || '正在生成回复…'}
          </span>
          <span style={{ fontSize: 12, color: 'var(--cds-text-muted)', flexShrink: 0 }}>
            · <StreamingElapsed key={statusKey} since={streamingSince} />
          </span>
        </div>
      )}

      {/* 底部指标与操作栏（调用方传入 actionBarSlot 时由其合并呈现紧凑遥测触发器，避免双行堆叠） */}
      {!streaming &&
        !actionBarSlot &&
        (hasContent ||
          onRetry ||
          Boolean(usage?.output_tokens) ||
          Boolean(tokensPerSec) ||
          Boolean(ttftMs) ||
          Boolean(durationMs) ||
          Boolean(costStatus && costStatus !== 'none') ||
          Boolean(costIncomplete) ||
          Boolean(unpricedSteps) ||
          Boolean(writeFailedSteps)) && (
          <div
            className="zw-prose-measure"
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              flexWrap: 'wrap',
              gap: '4px 12px',
              minHeight: 24,
              marginTop: 6,
            }}
          >
            <MessageMetricsFooter
              durationMs={durationMs}
              durationApiMs={durationApiMs}
              ttftMs={ttftMs}
              decodeDurationMs={decodeDurationMs}
              tokensPerSec={tokensPerSec}
              usage={usage}
              costUSD={costUSD}
              costStatus={costStatus}
              costIncomplete={costIncomplete}
              unpricedSteps={unpricedSteps}
              writeFailedSteps={writeFailedSteps}
              costsByCurrency={costsByCurrency}
              meta={meta}
            />
            {!actionBarSlot && (hasContent || onRetry) && (
              <div
                className="ai-hover-actions"
                data-visible={hovered || copied ? 'true' : undefined}
                style={{
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: 4,
                  height: 24,
                  marginLeft: 'auto',
                }}
              >
                {hasContent && (
                  <CdsButton
                    size="xs"
                    variant="ghost"
                    onClick={() => void handleCopy()}
                    style={{ fontSize: 13 }}
                    icon={
                      copied ? (
                        <Check size={11} style={{ color: 'var(--cds-success)' }} />
                      ) : (
                        <Copy size={11} />
                      )
                    }
                  >
                    {copied ? '已复制 Markdown' : '复制全文'}
                  </CdsButton>
                )}
                {onRetry && (
                  <CdsButton
                    size="xs"
                    variant="ghost"
                    onClick={onRetry}
                    title="重新发送本轮问题"
                    style={{ fontSize: 13 }}
                    icon={<RotateCw size={11} />}
                  >
                    重试本轮
                  </CdsButton>
                )}
              </div>
            )}
          </div>
        )}

      {!streaming && actionBarSlot}
    </div>
  )
}
