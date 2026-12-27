// 3.5 富文本诊断输入终端与 /、@、! 指令交互引擎 (ChatComposer) · ui/textarea 自写输入框 + @base-ui/react/menu
// - 三层 CJK 输入法合成守卫：isComposing / 229 + WebKit 500ms 延迟守卫 + beforeinput 捕获拦截
// - / 快捷指令引擎、@ 上下文引用引擎（拆出 ComposerTriggerPopover）与 ! 终端直连模式
// - 严守 1-Border Rule：单一外层容器阴影，单行永不折行底栏（+ 动作菜单 | footer 胶囊组 | 圆形发送/停止按钮）
import { useEffect, useMemo, useRef, useState } from 'react'
import type { ClipboardEvent as ReactClipboardEvent, DragEvent as ReactDragEvent, ReactNode } from 'react'
import { Menu } from '@base-ui/react/menu'
import { BorderBeam } from 'border-beam'
import { AtSign, BookmarkPlus, Check, CornerDownLeft, Hash, ListPlus, Paperclip, Plus, Sparkles, Terminal } from 'lucide-react'
import { useReducedMotion } from 'motion/react'
import { listAgentWorkspaceFilesFlat, listAgentSkills } from '../../api/ai'
import type { AgentSkillInfo, Effort, PermissionMode, SteerMode } from '../../api/ai'
import { getDeployments, getPods } from '../../api/k8s'
import { useOptionalApp } from '../../context/AppContext'
import { isImageAttachmentName } from '../ui'
import { Textarea } from '../ui/textarea'
import { FoldSend } from '../motion/FoldSend'
import { HaloDropzone } from '../motion/HaloDropzone'
import type { PendingAttachment, SelectedMentionChip, SelectedSkillChip } from './AttachmentChips'
import { ComposerTriggerPopover } from './ComposerTriggerPopover'
import type { MentionCandidateItem } from './ComposerTriggerPopover'
import { ComposerHeader } from './ComposerHeader'
import { ComposerGhostSuggestion } from './ComposerGhostSuggestion'
import { BUILTIN_SLASH_OPTIONS, MAX_MENTIONS, TRAILING_PUNCT_RE, normalizePastedFile } from './composerModel'
import type { ComposerClientCommand, QueuedFailedMessage, ScopedWorkloadRef, SlashOption } from './composerModel'
import {
  applyComposerTriggerReplacement,
  buildClusterMentionOptions,
  detectComposerTrigger,
} from './composerTriggers'
import type { ClusterMentionOption } from './composerTriggers'

export type { ComposerClientCommand, QueuedFailedMessage }

interface Props {
  value: string
  onChange: (v: string) => void
  onSubmit: (text: string) => void
  onSteer?: (text: string, mode: SteerMode) => Promise<boolean> | boolean | void
  onStage?: (text: string) => void
  steerQueue?: string[]
  followUpQueue?: string[]
  /** 可选覆盖集群列表（默认取 useOptionalApp().clusters） */
  clusterOptions?: readonly string[]
  loading: boolean
  canControlTurn?: boolean
  onCancel: () => void
  placeholder?: string
  footer?: ReactNode
  disabled?: boolean
  readOnly?: boolean
  attachments?: PendingAttachment[]
  onAddFiles?: (files: File[]) => void
  onRemoveAttachment?: (key: string) => void
  uploading?: boolean
  /** 当前会话 ID（用于 @ 检索工作区文件） */
  sessionId?: string
  /** 当前集群标识（用于 @ 全集群检索 K8s 资源） */
  cluster?: string
  namespaceOptions?: string[]
  /** 已知工作区文件路径列表（补充未落盘或刚产出的引用文件） */
  knownWorkspaceFiles?: string[]
  /** 客户端快捷指令回调（/new, /clear, /workspace, /ask, /auto） */
  onClientCommand?: (cmd: ComposerClientCommand) => void
  /** 当前权限模式 */
  permissionMode?: PermissionMode
  /** 是否允许 `!` 终端直连模式（仅持有 agent.shell.exec 的超管） */
  allowPlatformShell?: boolean
  /** 切换权限模式回调 */
  onChangePermissionMode?: (mode: PermissionMode) => void
  /** 发送失败暂存重试横幅 */
  queuedError?: QueuedFailedMessage | null
  onRetryQueued?: () => void
  onDismissQueued?: () => void
  /** 外部触发输入框聚焦（如点击历史消息「重新编辑」时自增） */
  autoFocusNonce?: number
  effort?: Effort
  effortPulseNonce?: number
  /** 浮层与触发器菜单展开方向（空态居中向下、对话态贴底向上） */
  popoverSide?: 'top' | 'bottom'
  promptSuggestion?: string | null; onAcceptSuggestion?: () => void; onDismissSuggestion?: () => void
}

export function ChatComposer({
  value,
  onChange,
  onSubmit,
  onSteer,
  onStage,
  steerQueue = [],
  followUpQueue = [],
  clusterOptions,
  loading,
  canControlTurn = true,
  onCancel,
  placeholder,
  footer,
  disabled,
  readOnly = false,
  attachments = [],
  onAddFiles,
  onRemoveAttachment,
  uploading = false,
  sessionId,
  cluster,
  namespaceOptions = [],
  knownWorkspaceFiles = [],
  onClientCommand,
  onChangePermissionMode,
  allowPlatformShell = true,
  queuedError,
  onRetryQueued,
  onDismissQueued,
  autoFocusNonce,
  effort,
  effortPulseNonce,
  popoverSide = 'top',
  promptSuggestion, onAcceptSuggestion, onDismissSuggestion,
}: Props) {
  const app = useOptionalApp()
  const reduced = useReducedMotion()
  const appClusters = app?.clusters
  const resolvedClusters = useMemo(() => clusterOptions ?? appClusters ?? [], [clusterOptions, appClusters])
  const inputWrapRef = useRef<HTMLDivElement>(null)
  const fileRef = useRef<HTMLInputElement>(null)
  const composing = useRef(false)
  const lastCompositionEnd = useRef(0)
  const [focused, setFocused] = useState(false)
  const [isComposing, setIsComposing] = useState(false)
  const [steeringBusy, setSteeringBusy] = useState(false)
  const [cursorPos, setCursorPos] = useState<number>(value.length)
  const dragDepth = useRef(0)
  const [dragOver, setDragOver] = useState(false)
  const pasteSeqRef = useRef(0)

  const getTextarea = () => inputWrapRef.current?.querySelector('textarea') ?? null

  useEffect(() => {
    if (!autoFocusNonce) return
    const el = getTextarea()
    if (!el) return
    el.focus()
    const end = el.value.length
    el.setSelectionRange(end, end)
  }, [autoFocusNonce])

  const [selectedSkills, setSelectedSkills] = useState<SelectedSkillChip[]>([])
  const [selectedMentions, setSelectedMentions] = useState<SelectedMentionChip[]>([])

  const [agentSkills, setAgentSkills] = useState<AgentSkillInfo[]>([])
  const skillsLoadedRef = useRef(false)

  const [wsFiles, setWsFiles] = useState<string[]>([])
  const [k8sItems, setK8sItems] = useState<{
    pods: ScopedWorkloadRef[]
    deploys: ScopedWorkloadRef[]
    clusterLoaded?: string
  }>({
    pods: [],
    deploys: [],
  })

  const [activeIndex, setActiveIndex] = useState(0)
  const canAttach = !!onAddFiles && !loading && !uploading && !readOnly
  const isShellMode = allowPlatformShell && value.trimStart().startsWith('!')
  const shellCmd = isShellMode ? value.trimStart().slice(1).trim() : ''

  const triggerState = useMemo((): {
    mode: 'slash' | 'mention' | 'cluster'
    query: string
    tokenStart: number
    tokenEnd: number
  } | null => {
    if (!value || isShellMode) return null
    const safeCursor = Math.max(0, Math.min(cursorPos, value.length))
    const textBeforeCursor = value.slice(0, safeCursor)
    if (!textBeforeCursor) return null

    const parsed = detectComposerTrigger(value, safeCursor)
    if (parsed?.kind === '#') {
      return {
        mode: 'cluster',
        query: parsed.query.toLowerCase(),
        tokenStart: parsed.start,
        tokenEnd: parsed.end,
      }
    }
    if (parsed?.kind === '/') {
      return {
        mode: 'slash',
        query: parsed.query.toLowerCase(),
        tokenStart: parsed.start,
        tokenEnd: parsed.end,
      }
    }

    const slashMatch = textBeforeCursor.match(/(?:^|\s)\/([a-zA-Z0-9_-]*)$/)
    if (slashMatch) {
      const fullMatch = slashMatch[0]
      const slashOffset = fullMatch.lastIndexOf('/')
      return {
        mode: 'slash',
        query: slashMatch[1].toLowerCase(),
        tokenStart: (slashMatch.index ?? 0) + slashOffset,
        tokenEnd: safeCursor,
      }
    }

    const mentionMatch = textBeforeCursor.match(/(?:^|[^a-zA-Z0-9._+~/-])@([^\s`@]*)$/)
    if (mentionMatch) {
      const fullMatch = mentionMatch[0]
      const atOffset = fullMatch.lastIndexOf('@')
      const cleanQuery = mentionMatch[1].replace(TRAILING_PUNCT_RE, '').toLowerCase()
      return {
        mode: 'mention',
        query: cleanQuery,
        tokenStart: (mentionMatch.index ?? 0) + atOffset,
        tokenEnd: safeCursor,
      }
    }

    return null
  }, [value, isShellMode, cursorPos])

  useEffect(() => {
    if (triggerState?.mode !== 'slash' || skillsLoadedRef.current) return
    skillsLoadedRef.current = true
    listAgentSkills()
      .then((res) => {
        const enabled = (res?.skills ?? []).filter((s) => s.enabled)
        setAgentSkills(enabled)
      })
      .catch(() => {})
  }, [triggerState?.mode])

  useEffect(() => {
    if (triggerState?.mode !== 'mention') return
    if (sessionId) {
      listAgentWorkspaceFilesFlat(sessionId)
        .then((entries) => {
          setWsFiles(entries.map((e) => e.name))
        })
        .catch(() => {})
    }
    const clusterKey = cluster || '_default'
    if (k8sItems.clusterLoaded !== clusterKey) {
      Promise.all([
        getPods({ cluster }).catch(() => ({ items: [] })),
        getDeployments({ cluster }).catch(() => ({ items: [] })),
      ]).then(([pRes, dRes]) => {
        const pods = (pRes?.items ?? [])
          .map((p: { metadata?: { namespace?: string; name?: string } }) => ({
            ns: p.metadata?.namespace ?? '',
            name: p.metadata?.name ?? '',
          }))
          .filter((item) => Boolean(item.name))
        const deploys = (dRes?.items ?? [])
          .map((d: { metadata?: { namespace?: string; name?: string } }) => ({
            ns: d.metadata?.namespace ?? '',
            name: d.metadata?.name ?? '',
          }))
          .filter((item) => Boolean(item.name))
        setK8sItems({ pods, deploys, clusterLoaded: clusterKey })
      })
    }
  }, [triggerState?.mode, sessionId, cluster, k8sItems.clusterLoaded])

  const slashCandidates = useMemo((): SlashOption[] => {
    if (triggerState?.mode !== 'slash') return []
    const q = triggerState.query
    const dynamicSkills: SlashOption[] = agentSkills.map((s) => ({
      id: `skill:${s.name}`,
      name: s.name,
      desc: s.description || '平台扩展诊断技能 (Agent Skill)',
      kind: 'skill',
    }))
    const all = [...BUILTIN_SLASH_OPTIONS, ...dynamicSkills]
    return all.filter((item) => item.name.toLowerCase().includes(q) || item.desc.toLowerCase().includes(q)).slice(0, 12)
  }, [triggerState, agentSkills])

  const mentionCandidates = useMemo((): MentionCandidateItem[] => {
    if (triggerState?.mode !== 'mention') return []
    const q = triggerState.query
    const list: MentionCandidateItem[] = []

    const allFiles = Array.from(new Set([...knownWorkspaceFiles, ...wsFiles]))
    for (const f of allFiles) {
      list.push({
        key: `file:${f}`,
        kind: 'file',
        label: f,
        value: f,
        desc: '工作区文件',
      })
    }

    for (const d of k8sItems.deploys) {
      const val = d.ns ? `${d.ns}/${d.name}` : d.name
      list.push({
        key: `deploy:${val}`,
        kind: 'deploy',
        label: d.name,
        value: val,
        desc: d.ns ? `Deployment · ${d.ns}` : 'Deployment',
      })
    }
    for (const p of k8sItems.pods) {
      const val = p.ns ? `${p.ns}/${p.name}` : p.name
      list.push({
        key: `pod:${val}`,
        kind: 'pod',
        label: p.name,
        value: val,
        desc: p.ns ? `Pod · ${p.ns}` : 'Pod',
      })
    }

    for (const ns of namespaceOptions) {
      list.push({
        key: `ns:${ns}`,
        kind: 'ns',
        label: ns,
        value: ns,
        desc: 'Namespace',
      })
    }

    return list
      .filter((c) => !q || c.label.toLowerCase().includes(q) || c.value.toLowerCase().includes(q))
      .slice(0, 12)
  }, [triggerState, knownWorkspaceFiles, wsFiles, k8sItems, namespaceOptions])

  const clusterCandidates = useMemo((): ClusterMentionOption[] => {
    if (triggerState?.mode !== 'cluster') return []
    return buildClusterMentionOptions(resolvedClusters, triggerState.query).slice(0, 12)
  }, [triggerState, resolvedClusters])

  const popoverItemsCount =
    triggerState?.mode === 'slash'
      ? slashCandidates.length
      : triggerState?.mode === 'cluster'
        ? clusterCandidates.length
        : triggerState?.mode === 'mention'
          ? mentionCandidates.length
          : 0
  const safeActiveIndex = popoverItemsCount > 0 ? activeIndex % popoverItemsCount : 0

  // 绑定底层 textarea 原生事件：CJK 合成追踪、beforeinput 拦截、点击/选区光标同步
  useEffect(() => {
    const el = getTextarea()
    if (!el) return
    const onCompStart = () => { composing.current = true; setIsComposing(true) }
    const onCompEnd = (ev: CompositionEvent) => { composing.current = false; setIsComposing(false); lastCompositionEnd.current = ev.timeStamp }
    const onBeforeInput = (ev: InputEvent) => {
      if (
        (ev.inputType === 'insertParagraph' || ev.inputType === 'insertLineBreak') &&
        (composing.current || ev.isComposing || Math.abs(ev.timeStamp - lastCompositionEnd.current) < 80)
      ) {
        ev.preventDefault()
      }
    }
    const syncCursor = () => {
      setCursorPos(el.selectionStart ?? el.value.length)
    }
    el.addEventListener('compositionstart', onCompStart)
    el.addEventListener('compositionend', onCompEnd)
    el.addEventListener('beforeinput', onBeforeInput, true)
    el.addEventListener('click', syncCursor)
    el.addEventListener('select', syncCursor)
    return () => {
      el.removeEventListener('compositionstart', onCompStart)
      el.removeEventListener('compositionend', onCompEnd)
      el.removeEventListener('beforeinput', onBeforeInput, true)
      el.removeEventListener('click', syncCursor)
      el.removeEventListener('select', syncCursor)
    }
  }, [])

  const [focusCursor, setFocusCursor] = useState<{ nonce: number; pos: number } | null>(null)

  useEffect(() => {
    if (!focusCursor) return
    const el = getTextarea()
    if (el) {
      el.focus()
      el.setSelectionRange(focusCursor.pos, focusCursor.pos)
    }
  }, [focusCursor])

  const replaceTriggerToken = (nextMiddle = '') => {
    if (!triggerState) return
    const before = value.slice(0, triggerState.tokenStart)
    const rawAfter = value.slice(triggerState.tokenEnd)
    const after = !nextMiddle && before.endsWith(' ') && rawAfter.startsWith(' ') ? rawAfter.slice(1) : rawAfter
    const nextVal = `${before}${nextMiddle}${after}`
    const nextCursor = before.length + nextMiddle.length
    onChange(nextVal)
    setCursorPos(nextCursor)
    setFocusCursor((prev) => ({ nonce: (prev?.nonce ?? 0) + 1, pos: nextCursor }))
  }

  const applySlashOption = (opt: SlashOption) => {
    if (!triggerState) return
    setActiveIndex(0)
    if (opt.kind === 'client' && opt.clientCmd) {
      if (opt.clientCmd === 'clear') {
        onChange('')
        setCursorPos(0)
        setSelectedSkills([])
        setSelectedMentions([])
      } else {
        replaceTriggerToken('')
        if (opt.clientCmd === 'ask') {
          onChangePermissionMode?.('default')
          onClientCommand?.('ask')
        } else if (opt.clientCmd === 'auto') {
          onChangePermissionMode?.('auto')
          onClientCommand?.('auto')
        } else {
          onClientCommand?.(opt.clientCmd)
        }
      }
      return
    }

    setSelectedSkills((prev) =>
      prev.some((s) => s.name === opt.name) ? prev : [...prev, { name: opt.name, description: opt.desc }],
    )
    const before = value.slice(0, triggerState.tokenStart)
    const after = value.slice(triggerState.tokenEnd)
    if (opt.kind === 'template' && opt.promptTemplate && !before.trim() && !after.trim()) {
      onChange(opt.promptTemplate)
      setCursorPos(opt.promptTemplate.length)
      setFocusCursor((prev) => ({ nonce: (prev?.nonce ?? 0) + 1, pos: opt.promptTemplate!.length }))
    } else {
      replaceTriggerToken('')
    }
  }

  const applyMentionCandidate = (cand: MentionCandidateItem) => {
    if (!triggerState) return
    setActiveIndex(0)
    setSelectedMentions((prev) => {
      if (prev.length >= MAX_MENTIONS || prev.some((m) => m.key === cand.key)) return prev
      return [...prev, { key: cand.key, kind: cand.kind, label: cand.label, value: cand.value }]
    })
    replaceTriggerToken('')
  }

  const applyClusterOption = (opt: ClusterMentionOption) => {
    if (!triggerState) return
    setActiveIndex(0)
    const { nextValue, nextCursor } = applyComposerTriggerReplacement(
      value,
      {
        kind: '#',
        query: triggerState.query,
        start: triggerState.tokenStart,
        end: triggerState.tokenEnd,
      },
      opt.insertText,
    )
    onChange(nextValue)
    setCursorPos(nextCursor)
    setFocusCursor((prev) => ({ nonce: (prev?.nonce ?? 0) + 1, pos: nextCursor }))
  }

  const addFiles = (list: FileList | null) => {
    const files = Array.from(list ?? [])
    if (files.length > 0) onAddFiles?.(files)
  }

  const onDrop = (e: ReactDragEvent) => {
    e.preventDefault()
    dragDepth.current = 0
    setDragOver(false)
    if (canAttach) addFiles(e.dataTransfer.files)
  }

  const onPaste = (e: ReactClipboardEvent<HTMLElement>) => {
    if (!canAttach || !e.clipboardData) return
    const plainText = e.clipboardData.getData('text/plain')
    const hasHtml = Array.from(e.clipboardData.types ?? []).includes('text/html')
    if (plainText && plainText.trim().length > 0 && hasHtml) return

    const rawFiles: File[] = []
    if (e.clipboardData.items && e.clipboardData.items.length > 0) {
      for (const item of Array.from(e.clipboardData.items)) {
        if (item.kind === 'file') {
          const f = item.getAsFile()
          if (f) rawFiles.push(f)
        }
      }
    }
    if (rawFiles.length === 0 && e.clipboardData.files && e.clipboardData.files.length > 0) {
      rawFiles.push(...Array.from(e.clipboardData.files))
    }
    if (rawFiles.length === 0) return

    e.preventDefault()
    const normalized = rawFiles.map((f) => {
      pasteSeqRef.current += 1
      return normalizePastedFile(f, pasteSeqRef.current)
    })
    onAddFiles?.(normalized)
  }

  const submit = () => {
    if (readOnly) return
    const text = value.trim()
    if (isShellMode) {
      if (!shellCmd || loading || uploading) return
      onSubmit(text)
      return
    }
    const hasExtras = attachments.length > 0 || selectedSkills.length > 0 || selectedMentions.length > 0
    if ((!text && !hasExtras) || loading || disabled || uploading) return

    let prefix = ''
    if (selectedSkills.length > 0) {
      prefix += `[激活技能: ${selectedSkills.map((s) => s.name).join(', ')}]\n`
    }
    if (selectedMentions.length > 0) {
      prefix += `[引用上下文: ${selectedMentions.map((m) => `${m.kind}:${m.value}`).join(', ')}]\n`
    }
    if (prefix) prefix += '\n'

    const hasSkillOrMention = selectedSkills.length > 0 || selectedMentions.length > 0
    const allImages =
      attachments.length > 0 && attachments.every((a) => isImageAttachmentName(a.file.name, a.file.type))
    const defaultPrompt = hasSkillOrMention
      ? '请结合上述激活技能与引用上下文进行分析诊断。'
      : allImages
        ? '请查看并分析我上传的图片内容。'
        : '请查看我上传的文件。'
    const finalPrompt = `${prefix}${text || defaultPrompt}`
    setSelectedSkills([])
    setSelectedMentions([])
    onSubmit(finalPrompt)
  }

  const canSteer = Boolean(loading && onSteer && canControlTurn && !uploading && !steeringBusy && !isShellMode && !disabled && !readOnly && value.trim())
  const canStage = Boolean(loading && onStage && !uploading && !isShellMode && !disabled && !readOnly && value.trim())

  const submitSteer = async (mode: SteerMode) => {
    const text = value.trim()
    if (readOnly || !onSteer || !canControlTurn || !loading || uploading || steeringBusy || isShellMode || disabled || !text) return
    setSteeringBusy(true)
    try {
      await onSteer(text, mode)
    } finally {
      setSteeringBusy(false)
    }
  }

  const canSend =
    !readOnly &&
    !uploading &&
    !loading &&
    (isShellMode
      ? Boolean(shellCmd)
      : !disabled &&
        (Boolean(value.trim()) ||
          attachments.length > 0 ||
          selectedSkills.length > 0 ||
          selectedMentions.length > 0))

  const insertTriggerAtCursor = (char: '/' | '@' | '#') => {
    const el = getTextarea()
    const pos = el?.selectionStart ?? (cursorPos !== null ? Math.min(cursorPos, value.length) : value.length)
    const before = value.slice(0, pos)
    const after = value.slice(pos)
    const needSpace = before.length > 0 && !/\s$/.test(before)
    const inserted = `${needSpace ? ' ' : ''}${char}`
    const nextVal = `${before}${inserted}${after}`
    const nextCursor = before.length + inserted.length
    onChange(nextVal)
    setCursorPos(nextCursor)
    setFocusCursor((prev) => ({ nonce: (prev?.nonce ?? 0) + 1, pos: nextCursor }))
  }

  const hasChips =
    attachments.length > 0 || selectedSkills.length > 0 || selectedMentions.length > 0
  const showGhost = Boolean(promptSuggestion && !value && !isComposing && !loading && !readOnly && !disabled && !dragOver && !isShellMode && !hasChips)
  const acceptGhostSuggestion = () => {
    if (!promptSuggestion) return
    onChange(promptSuggestion); setCursorPos(promptSuggestion.length)
    setFocusCursor((prev) => ({ nonce: (prev?.nonce ?? 0) + 1, pos: promptSuggestion.length }))
    onAcceptSuggestion?.()
  }
  const hasPendingQueues = steerQueue.length > 0 || followUpQueue.length > 0
  const hasHeader = Boolean(hasPendingQueues || queuedError || isShellMode || hasChips)

  return (
    <div
      data-cds="ChatComposer"
      onDragEnter={(e) => {
        if (!canAttach || !e.dataTransfer.types.includes('Files')) return
        dragDepth.current += 1
        setDragOver(true)
      }}
      onDragOver={(e) => {
        if (canAttach && e.dataTransfer.types.includes('Files')) e.preventDefault()
      }}
      onDragLeave={() => {
        dragDepth.current = Math.max(0, dragDepth.current - 1)
        if (dragDepth.current === 0) setDragOver(false)
      }}
      onDrop={onDrop}
      className="cds-composer-shadow"
      data-focused={focused ? 'true' : undefined}
      style={{
        borderRadius: 'var(--cds-radius-composer, 14px)',
        padding: '10px 12px 9px',
        zIndex: triggerState ? 30 : undefined,
      }}
    >
      <div
        aria-hidden="true"
        data-cds="ComposerBorderBeam"
        data-effort-pulse-nonce={effortPulseNonce ?? 0}
        className="pointer-events-none absolute inset-0 rounded-[inherit] overflow-hidden"
      >
        {!reduced && (loading || (effortPulseNonce !== undefined && effortPulseNonce > 0)) && (
          <BorderBeam
            size="line"
            active={loading || Boolean(effortPulseNonce && effortPulseNonce > 0)}
            theme={app?.resolvedTheme ?? 'dark'}
            colorVariant={effort === 'max' ? 'sunset' : effort === 'high' ? 'gold' : 'forest'}
            strength={loading ? 0.85 : 0.65}
            className="w-full h-full"
          >
            <span className="block w-full h-full rounded-[inherit]" />
          </BorderBeam>
        )}
      </div>

      <HaloDropzone
        active={dragOver}
        title="松手添加至会话工作区"
        description="支持图片、日志、YAML、JSON、代码与配置文件（自动挂载至本轮上下文）"
      />

      {triggerState && popoverItemsCount > 0 && (
        <ComposerTriggerPopover
          mode={triggerState.mode}
          slashCandidates={slashCandidates}
          mentionCandidates={mentionCandidates}
          clusterCandidates={clusterCandidates}
          activeIndex={safeActiveIndex}
          onHoverIndex={setActiveIndex}
          onPickSlash={applySlashOption}
          onPickMention={applyMentionCandidate}
          onPickCluster={applyClusterOption}
          placement={popoverSide}
        />
      )}

      {onAddFiles && (
        <input
          ref={fileRef}
          type="file"
          multiple
          style={{ display: 'none' }}
          onChange={(e) => {
            addFiles(e.target.files)
            e.target.value = ''
          }}
        />
      )}

      {/* ChatComposer owns its textarea (no Sender): data-shell-mode / cds-ai-sender keep the global bare-input focus rule */}
      <div
        className="cds-ai-sender flex w-full flex-col"
        data-shell-mode={isShellMode ? 'true' : 'false'}
      >
        {hasHeader ? (
          <ComposerHeader
            value={value}
            onChange={onChange}
            steerQueue={steerQueue}
            followUpQueue={followUpQueue}
            queuedError={queuedError}
            onRetryQueued={onRetryQueued}
            onDismissQueued={onDismissQueued}
            isShellMode={isShellMode}
            hasChips={hasChips}
            attachments={attachments}
            uploading={uploading}
            onRemoveAttachment={onRemoveAttachment}
            selectedSkills={selectedSkills}
            onRemoveSkill={(name) => setSelectedSkills((prev) => prev.filter((s) => s.name !== name))}
            selectedMentions={selectedMentions}
            onRemoveMention={(key) => setSelectedMentions((prev) => prev.filter((m) => m.key !== key))}
          />
        ) : null}
        <div
          ref={inputWrapRef}
          className="relative px-0.5 pt-0.5 pb-1.5"
          onMouseDown={(e) => {
            // clicking padding / header area must not blur the textarea (same as the previous Sender wrapper)
            if (e.target !== getTextarea()) e.preventDefault()
          }}
        >
          {showGhost && promptSuggestion ? <ComposerGhostSuggestion text={promptSuggestion} onAccept={acceptGhostSuggestion} /> : null}
          <Textarea
            aria-label="诊断指令输入框"
            value={value}
            readOnly={readOnly}
            autoSize={{ minRows: 2, maxRows: 6 }}
            variant="borderless"
            className="max-h-[136px] resize-none overflow-y-auto! rounded-none border-0 bg-transparent px-0 py-0.5 text-[14px] leading-[22px] text-[var(--cds-text-primary)] caret-[var(--cds-interact)] hover:bg-transparent focus-visible:bg-transparent"
            style={isShellMode ? { fontFamily: 'var(--cds-font-mono)' } : undefined}
            placeholder={
              showGhost ? '' : dragOver
                ? '松手即可添加附件'
                : (placeholder ??
                  (allowPlatformShell
                    ? '输入排障问题，键入 / 唤起技能，@ 引用资源，或以 ! 执行终端命令'
                    : '输入排障问题，键入 / 唤起技能，或 @ 引用资源'))
            }
            onChange={(e) => {
              onChange(e.target.value)
              setCursorPos(e.target.selectionStart ?? e.target.value.length)
            }}
            onKeyUp={() => {
              const el = getTextarea()
              if (el) setCursorPos(el.selectionStart ?? el.value.length)
            }}
            onFocus={() => setFocused(true)}
            onBlur={() => setFocused(false)}
            onPaste={onPaste}
            onKeyDown={(e) => {
              if (composing.current || e.nativeEvent.isComposing || e.keyCode === 229) return
              const isWebKit =
                typeof navigator !== 'undefined' &&
                /AppleWebKit/.test(navigator.userAgent) &&
                !/Chrome/.test(navigator.userAgent)
              if (isWebKit && Math.abs(e.timeStamp - lastCompositionEnd.current) < 500) return
              if (readOnly) return

              if (showGhost && !triggerState && !e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey) {
                if (e.key === 'Tab' || e.key === 'ArrowRight') { e.preventDefault(); acceptGhostSuggestion(); return }
                if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); onDismissSuggestion?.(); return }
              }

              if (isShellMode) {
                if (e.key === 'Escape') {
                  e.preventDefault()
                  e.stopPropagation()
                  onChange(value.replace(/^\s*!\s*/, ''))
                  return
                }
                if (e.key === 'Backspace' && !shellCmd) {
                  e.preventDefault()
                  onChange('')
                  setCursorPos(0)
                  return
                }
              }

              if (triggerState && popoverItemsCount > 0) {
                if (e.key === 'ArrowDown') {
                  e.preventDefault()
                  setActiveIndex((i) => (i + 1) % popoverItemsCount)
                  return
                }
                if (e.key === 'ArrowUp') {
                  e.preventDefault()
                  setActiveIndex((i) => (i - 1 + popoverItemsCount) % popoverItemsCount)
                  return
                }
                if (e.key === 'Enter' || e.key === 'Tab') {
                  e.preventDefault()
                  if (triggerState.mode === 'slash') {
                    const target = slashCandidates[safeActiveIndex] ?? slashCandidates[0]
                    if (target) applySlashOption(target)
                  } else if (triggerState.mode === 'cluster') {
                    const target = clusterCandidates[safeActiveIndex] ?? clusterCandidates[0]
                    if (target) applyClusterOption(target)
                  } else {
                    const target = mentionCandidates[safeActiveIndex] ?? mentionCandidates[0]
                    if (target) applyMentionCandidate(target)
                  }
                  return
                }
                if (e.key === 'Escape') {
                  e.preventDefault()
                  e.stopPropagation()
                  replaceTriggerToken('')
                  return
                }
              }

              if (e.key === 'Enter' && e.altKey && !e.shiftKey) {
                if (canStage && onStage) {
                  e.preventDefault()
                  onStage(value.trim())
                  return
                }
              }

              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault()
                if (loading && onSteer) {
                  void submitSteer('steer')
                } else {
                  submit()
                }
                return
              }
            }}
          />
        </div>
        <div className="pt-1">
          <div data-cds="ChatComposerToolbar" className="cds-composer-toolbar">
            <Menu.Root>
              <Menu.Trigger
                type="button"
                aria-label={allowPlatformShell ? '添加附件、技能或切换终端模式' : '添加附件或技能'}
                title={allowPlatformShell ? '添加附件、/ 技能、@ 引用或 ! 终端模式' : '添加附件、/ 技能或 @ 引用'}
                disabled={loading || uploading || readOnly}
                className="cds-composer-icon-btn"
              >
                <Plus size={15} />
              </Menu.Trigger>
              <Menu.Portal>
                <Menu.Positioner
                  side={popoverSide}
                  align="start"
                  sideOffset={8}
                  collisionPadding={10}
                  collisionAvoidance={{ side: 'flip', align: 'shift', fallbackAxisSide: 'none' }}
                  className="cds-base-positioner"
                >
                  <Menu.Popup className="cds-base-popup cds-base-menu-popup cds-composer-add-menu">
                    {onAddFiles && (
                      <>
                        <Menu.Item
                          className="cds-base-menu-item"
                          disabled={!canAttach}
                          onClick={() => fileRef.current?.click()}
                        >
                          <span className="cds-add-menu-icon"><Paperclip size={15} /></span>
                          <span className="cds-add-menu-text">
                            <span className="cds-add-menu-title">上传附件或图片</span>
                            <span className="cds-add-menu-desc">日志、配置文件、截图</span>
                          </span>
                        </Menu.Item>
                        <div className="cds-add-menu-sep" role="separator" />
                      </>
                    )}
                    <Menu.Item
                      className="cds-base-menu-item"
                      disabled={loading || uploading || readOnly}
                      onClick={() => insertTriggerAtCursor('/')}
                    >
                      <span className="cds-add-menu-icon"><Sparkles size={15} /></span>
                      <span className="cds-add-menu-text">
                        <span className="cds-add-menu-title">诊断技能与指令</span>
                        <span className="cds-add-menu-desc">调用预置排查流程</span>
                      </span>
                      <kbd className="cds-add-menu-kbd">/</kbd>
                    </Menu.Item>
                    <Menu.Item
                      className="cds-base-menu-item"
                      disabled={loading || uploading || readOnly}
                      onClick={() => insertTriggerAtCursor('@')}
                    >
                      <span className="cds-add-menu-icon"><AtSign size={15} /></span>
                      <span className="cds-add-menu-text">
                        <span className="cds-add-menu-title">引用资源</span>
                        <span className="cds-add-menu-desc">文件或 K8s 资源作为上下文</span>
                      </span>
                      <kbd className="cds-add-menu-kbd">@</kbd>
                    </Menu.Item>
                    <Menu.Item
                      className="cds-base-menu-item"
                      disabled={loading || uploading || readOnly}
                      onClick={() => insertTriggerAtCursor('#')}
                    >
                      <span className="cds-add-menu-icon"><Hash size={15} /></span>
                      <span className="cds-add-menu-text">
                        <span className="cds-add-menu-title">切换集群上下文</span>
                        <span className="cds-add-menu-desc">输入 # 检索已授权集群</span>
                      </span>
                      <kbd className="cds-add-menu-kbd">#</kbd>
                    </Menu.Item>
                    {allowPlatformShell && (
                      <Menu.Item
                        className="cds-base-menu-item"
                        disabled={loading || uploading || readOnly}
                        onClick={() => {
                          if (isShellMode) {
                            onChange(value.replace(/^\s*!\s*/, ''))
                          } else {
                            onChange(`! ${value.trimStart()}`)
                          }
                          getTextarea()?.focus()
                        }}
                      >
                        <span className="cds-add-menu-icon"><Terminal size={15} /></span>
                        <span className="cds-add-menu-text">
                          <span className="cds-add-menu-title">终端直连模式</span>
                          <span className="cds-add-menu-desc">直接执行命令，不消耗 Token</span>
                        </span>
                        {isShellMode ? (
                          <Check size={14} style={{ color: 'var(--cds-interact-text)' }} aria-label="已开启" />
                        ) : (
                          <kbd className="cds-add-menu-kbd">!</kbd>
                        )}
                      </Menu.Item>
                    )}
                  </Menu.Popup>
                </Menu.Positioner>
              </Menu.Portal>
            </Menu.Root>

            {footer}

            {loading ? (
              <div className="zw-steer-actions">
                {onStage && (
                  <button
                    type="button"
                    className="zw-steer-btn"
                    data-mode="stage"
                    aria-label="暂存排队"
                    title="暂存到本地待发队列，可编辑与排序 (Alt+Enter)"
                    disabled={!canStage}
                    onClick={() => onStage(value.trim())}
                  >
                    <BookmarkPlus size={12} aria-hidden="true" />
                    <span>暂存排队</span>
                  </button>
                )}
                {onSteer && (
                  <>
                    <button
                      type="button"
                      className="zw-steer-btn"
                      data-mode="follow_up"
                      aria-label="排队追问"
                      title="当前回合结束后依次追问"
                      disabled={!canSteer}
                      onClick={() => void submitSteer('follow_up')}
                    >
                      <ListPlus size={12} aria-hidden="true" />
                      <span>排队追问</span>
                    </button>
                    <button
                      type="button"
                      className="zw-steer-btn"
                      data-mode="steer"
                      aria-label="插话纠偏"
                      title="在当前回合下一步立即插入纠偏指令 (Enter)"
                      disabled={!canSteer}
                      onClick={() => void submitSteer('steer')}
                    >
                      <CornerDownLeft size={12} aria-hidden="true" />
                      <span>插话纠偏</span>
                    </button>
                  </>
                )}
                <FoldSend
                  mode="stop"
                  disabled={!canControlTurn}
                  onClick={onCancel}
                  ariaLabel="停止生成"
                  title={canControlTurn ? '停止生成' : '正在同步回合标识，暂无法停止'}
                />
              </div>
            ) : (
              <FoldSend
                mode="send"
                disabled={!canSend}
                onClick={submit}
                ariaLabel="发送消息"
                title={canSend ? '发送 (Enter) · Shift+Enter 换行' : '输入问题后按 Enter 发送'}
              />
            )}
          </div>
        </div>
      </div>
    </div>
  )
}
