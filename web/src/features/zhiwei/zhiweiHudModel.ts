// 知微悬浮态势卡与产物分型纯函数模型：
// 产物分类、轮次基线快照与增量识别、防抢焦自动弹出判定、HUD 四态机及实时焦点摘要。
// 保持零 React / DOM 依赖，供 node:test 直接执行单测。
import type { TodoItem } from '../../api/ai.ts'
import { collectEditedPaths, normalizeWorkspacePath } from '../../lib/aiInspectorModel.ts'
import { effectiveToolsOf } from '../../lib/sessionListModel.ts'
import type { LiveWriteBuffer, ZhiweiChatMessage } from '../../stores/useZhiweiStore.ts'
import type { SubagentLiveItem } from '../../stores/zhiweiLifecycleModel.ts'

export type ArtifactTurnChange = 'created' | 'updated' | 'existing'

export type ArtifactCategory =
  | 'html'
  | 'pdf'
  | 'markdown'
  | 'mermaid'
  | 'image'
  | 'office'
  | 'code'
  | 'other'

export interface TurnBaselineFile {
  size: number
  mtimeMs: number
}

export interface HudOutputFileInput {
  path: string
  size?: number
  mtime?: string | number
  streaming?: boolean
  lineCount?: number
  isLatest?: boolean
}

export interface HudPanelToolInput {
  id: string
  name: string
  input: unknown
  status: 'running' | 'done' | 'error' | 'denied'
  parentId?: string | null
  description?: string
  subagentType?: string
}

export interface ClassifiedOutputFile {
  path: string
  size?: number
  mtime?: string | number
  mtimeMs: number
  streaming?: boolean
  lineCount?: number
  isLatest: boolean
  turnChange: ArtifactTurnChange
  isDeliverable: boolean
  canAutoPopPreview: boolean
  autoPopPriority: number
  category: ArtifactCategory
  typeBadge: string
  versionKey: string
  unread: boolean
}

export type HudDisplayMode = 'hidden' | 'floating-card' | 'floating-pill' | 'artifact-stage'
export type HudUserPref = 'auto' | 'pill' | 'hidden' | 'expanded'

export type AutoPopDecision =
  | {
      action: 'open'
      path: string
      versionKey: string
      reason: 'streaming-deliverable' | 'new-deliverable'
    }
  | { action: 'notify-tab'; path: string; versionKey: string }
  | { action: 'pill-hint'; path: string; versionKey: string }
  | { action: 'none' }

export interface LiveFocusSummary {
  headline: string
  badgeText: string
  completedTodos: number
  totalTodos: number
  progressPct: number | null
  statusKind: 'streaming' | 'ready' | 'warning' | 'error' | 'idle'
  runningSubagents: number
  unreadCount: number
  turnOutputCount: number
}

const IMAGE_EXTS = new Set(['png', 'jpg', 'jpeg', 'webp', 'gif', 'svg'])
const OFFICE_EXTS = new Set(['docx', 'xlsx', 'pptx', 'doc', 'xls', 'ppt'])
const CODE_EXTS = new Set([
  'ts',
  'tsx',
  'js',
  'jsx',
  'mjs',
  'cjs',
  'py',
  'go',
  'rs',
  'java',
  'kt',
  'c',
  'cpp',
  'h',
  'hpp',
  'cs',
  'rb',
  'php',
  'sh',
  'bash',
  'zsh',
  'ps1',
  'yaml',
  'yml',
  'json',
  'toml',
  'ini',
  'conf',
  'cfg',
  'sql',
  'xml',
  'css',
  'scss',
  'less',
  'vue',
  'svelte',
  'tf',
  'hcl',
  'ipynb',
])
const WRITE_TOOL_NAMES = new Set(['Write', 'Edit', 'MultiEdit', 'NotebookEdit'])

function stripMcpToolPrefix(name: string): string {
  return name.replace(/^mcp__(?:kubea|kubernetes|k8s|vm)__/, '')
}

export function parseArtifactMtimeMs(mtime?: string | number): number {
  if (typeof mtime === 'number') {
    if (!Number.isFinite(mtime) || mtime <= 0) return 0
    return mtime < 1e12 ? mtime * 1000 : mtime
  }
  if (typeof mtime === 'string' && mtime.trim()) {
    const ms = Date.parse(mtime)
    return Number.isFinite(ms) ? ms : 0
  }
  return 0
}

export function classifyArtifactType(path: string): {
  category: ArtifactCategory
  typeBadge: string
  isDeliverable: boolean
  canAutoPopPreview: boolean
  autoPopPriority: number
} {
  const base = (path.split('/').pop() ?? path).toLowerCase()
  const dotIdx = base.lastIndexOf('.')
  const ext = dotIdx > 0 && dotIdx < base.length - 1 ? base.slice(dotIdx + 1) : ''

  if (ext === 'html' || ext === 'htm') {
    return {
      category: 'html',
      typeBadge: 'HTML',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 100,
    }
  }
  if (ext === 'pdf') {
    return {
      category: 'pdf',
      typeBadge: 'PDF',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 90,
    }
  }
  if (ext === 'md' || ext === 'markdown') {
    return {
      category: 'markdown',
      typeBadge: 'MD',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 80,
    }
  }
  if (ext === 'mmd' || ext === 'mermaid') {
    return {
      category: 'mermaid',
      typeBadge: 'MMD',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 75,
    }
  }
  if (IMAGE_EXTS.has(ext)) {
    return {
      category: 'image',
      typeBadge: 'IMG',
      isDeliverable: true,
      canAutoPopPreview: true,
      autoPopPriority: 70,
    }
  }
  if (OFFICE_EXTS.has(ext)) {
    return {
      category: 'office',
      typeBadge: ext.toUpperCase(),
      isDeliverable: true,
      canAutoPopPreview: false,
      autoPopPriority: 0,
    }
  }
  const category: ArtifactCategory = CODE_EXTS.has(ext) ? 'code' : 'other'
  const typeBadge = ext ? ext.slice(0, 4).toUpperCase() : 'FILE'
  return {
    category,
    typeBadge,
    isDeliverable: false,
    canAutoPopPreview: false,
    autoPopPriority: 0,
  }
}

export function snapshotWorkspaceBaseline(
  diskEntries: ReadonlyArray<{ name: string; dir?: boolean; size?: number; mtime?: string | number }>,
): Record<string, TurnBaselineFile> {
  const out: Record<string, TurnBaselineFile> = {}
  for (const entry of diskEntries) {
    if (entry.dir) continue
    const rel = normalizeWorkspacePath(entry.name)
    if (!rel || rel === 'uploads' || rel.startsWith('uploads/')) continue
    out[rel] = {
      size: entry.size ?? 0,
      mtimeMs: parseArtifactMtimeMs(entry.mtime),
    }
  }
  return out
}

export function diffChangedDeliverables(
  diskEntries: ReadonlyArray<{ name: string; dir?: boolean; size?: number; mtime?: string | number }>,
  baseline: Record<string, TurnBaselineFile>,
  turnWritePaths: ReadonlyArray<string>,
): string[] {
  const writeSet = new Set(turnWritePaths)
  const out: string[] = []
  for (const entry of diskEntries) {
    if (entry.dir) continue
    const rel = normalizeWorkspacePath(entry.name)
    if (!rel || rel === 'uploads' || rel.startsWith('uploads/')) continue
    if (!classifyArtifactType(rel).isDeliverable) continue
    const base = baseline[rel]
    const mtimeMs = parseArtifactMtimeMs(entry.mtime)
    const changed =
      !base ||
      writeSet.has(rel) ||
      mtimeMs > base.mtimeMs ||
      (entry.size != null && entry.size !== base.size)
    if (changed) out.push(rel)
  }
  return out
}

function collectMessageWritePaths(
  msg: ZhiweiChatMessage,
  recordedDeliverables: ReadonlyArray<string> | undefined,
  target: Set<string>,
): void {
  for (const raw of recordedDeliverables ?? []) {
    const rel = normalizeWorkspacePath(raw)
    if (rel && !rel.startsWith('uploads/')) target.add(rel)
  }
  for (const t of effectiveToolsOf(msg)) {
    if (t.status === 'error' || t.status === 'denied') continue
    const short = stripMcpToolPrefix(t.name)
    if (!WRITE_TOOL_NAMES.has(short)) continue
    for (const p of collectEditedPaths([{ name: short, input: t.input }])) {
      if (p && !p.startsWith('uploads/')) target.add(p)
    }
  }
}

export function computeHistoricalTurnWriteSets(
  messages: ReadonlyArray<ZhiweiChatMessage>,
  turnDeliverablesByMsgIdx?: Readonly<Record<number, string[]>>,
): { latestTurnPaths: Set<string>; firstWriteInLatestTurnPaths: Set<string> } {
  let lastAssistantIdx = -1
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i].role === 'assistant') {
      lastAssistantIdx = i
      break
    }
  }
  const latestTurnPaths = new Set<string>()
  const firstWriteInLatestTurnPaths = new Set<string>()
  if (lastAssistantIdx < 0) {
    return { latestTurnPaths, firstWriteInLatestTurnPaths }
  }

  const priorWritePaths = new Set<string>()
  for (let i = 0; i < lastAssistantIdx; i++) {
    const m = messages[i]
    if (m.role !== 'assistant') continue
    collectMessageWritePaths(m, turnDeliverablesByMsgIdx?.[i], priorWritePaths)
  }

  collectMessageWritePaths(
    messages[lastAssistantIdx],
    turnDeliverablesByMsgIdx?.[lastAssistantIdx],
    latestTurnPaths,
  )

  for (const p of latestTurnPaths) {
    if (!priorWritePaths.has(p)) firstWriteInLatestTurnPaths.add(p)
  }
  return { latestTurnPaths, firstWriteInLatestTurnPaths }
}

export function classifyTurnOutputs(opts: {
  outputs: ReadonlyArray<HudOutputFileInput>
  baseline: Record<string, TurnBaselineFile> | null
  currentTurnWritePaths: ReadonlySet<string>
  seenVersions: Readonly<Record<string, string>>
  latestTurnPaths?: ReadonlySet<string>
  firstWriteInLatestTurnPaths?: ReadonlySet<string>
}): ClassifiedOutputFile[] {
  if (opts.outputs.length === 0) return []

  const indexed = opts.outputs.map((item, idx) => {
    const mtimeMs = parseArtifactMtimeMs(item.mtime)
    const cls = classifyArtifactType(item.path)
    let turnChange: ArtifactTurnChange = 'existing'

    if (opts.baseline !== null) {
      const base = opts.baseline[item.path]
      if (!base) {
        turnChange = 'created'
      } else if (
        opts.currentTurnWritePaths.has(item.path) ||
        mtimeMs > base.mtimeMs ||
        (item.size != null && item.size !== base.size) ||
        Boolean(item.streaming)
      ) {
        turnChange = 'updated'
      }
    } else if (opts.latestTurnPaths?.has(item.path)) {
      turnChange = opts.firstWriteInLatestTurnPaths?.has(item.path) ? 'created' : 'updated'
    }

    const versionKey = `${mtimeMs}:${item.size ?? 0}:${item.streaming ? 'live' : 'disk'}`
    const unread =
      opts.baseline !== null &&
      turnChange !== 'existing' &&
      opts.seenVersions[item.path] !== versionKey

    const classified: ClassifiedOutputFile = {
      path: item.path,
      size: item.size,
      mtime: item.mtime,
      mtimeMs,
      streaming: item.streaming,
      lineCount: item.lineCount,
      isLatest: Boolean(item.isLatest),
      turnChange,
      isDeliverable: cls.isDeliverable,
      canAutoPopPreview: cls.canAutoPopPreview,
      autoPopPriority: cls.autoPopPriority,
      category: cls.category,
      typeBadge: cls.typeBadge,
      versionKey,
      unread,
    }
    return { classified, idx }
  })

  return indexed
    .toSorted((a, b) => {
      const aStream = a.classified.streaming ? 1 : 0
      const bStream = b.classified.streaming ? 1 : 0
      if (aStream !== bStream) return bStream - aStream

      const aTurn = a.classified.turnChange !== 'existing' ? 1 : 0
      const bTurn = b.classified.turnChange !== 'existing' ? 1 : 0
      if (aTurn !== bTurn) return bTurn - aTurn

      const aDeliv = a.classified.isDeliverable ? 1 : 0
      const bDeliv = b.classified.isDeliverable ? 1 : 0
      if (aDeliv !== bDeliv) return bDeliv - aDeliv

      if (a.classified.mtimeMs !== b.classified.mtimeMs) {
        return b.classified.mtimeMs - a.classified.mtimeMs
      }
      return a.idx - b.idx
    })
    .map((x) => x.classified)
}

export function pickAutoPopDeliverable(opts: {
  outputs: ReadonlyArray<ClassifiedOutputFile>
  stageWidth: number
  isCompactViewport: boolean
  splitSessionActive: boolean
  selectedArtifactPath: string | null
  selectedByUser: boolean
  currentTurnSeq: number
  dismissedAutoPopTurnSeq: number | null
  alreadyAutoPoppedKeys: ReadonlySet<string>
}): AutoPopDecision {
  const candidates = opts.outputs.filter(
    (o) =>
      o.turnChange !== 'existing' &&
      o.canAutoPopPreview &&
      !(opts.selectedByUser && o.path === opts.selectedArtifactPath) &&
      !opts.alreadyAutoPoppedKeys.has(`${opts.currentTurnSeq}:${o.path}`),
  )
  if (candidates.length === 0) return { action: 'none' }

  const best = candidates.toSorted((a, b) => {
    if (a.autoPopPriority !== b.autoPopPriority) {
      return b.autoPopPriority - a.autoPopPriority
    }
    const aStream = a.streaming ? 1 : 0
    const bStream = b.streaming ? 1 : 0
    if (aStream !== bStream) return bStream - aStream
    return b.mtimeMs - a.mtimeMs
  })[0]

  if (
    opts.selectedArtifactPath &&
    opts.selectedByUser &&
    opts.selectedArtifactPath !== best.path
  ) {
    return { action: 'notify-tab', path: best.path, versionKey: best.versionKey }
  }

  if (opts.isCompactViewport || opts.splitSessionActive || opts.stageWidth < 1040) {
    return { action: 'pill-hint', path: best.path, versionKey: best.versionKey }
  }

  if (opts.dismissedAutoPopTurnSeq === opts.currentTurnSeq) {
    return { action: 'none' }
  }

  return {
    action: 'open',
    path: best.path,
    versionKey: best.versionKey,
    reason: best.streaming ? 'streaming-deliverable' : 'new-deliverable',
  }
}

export const HUD_LAYOUT = {
  RAIL_WIDTH: 272,
  COMPACT_BREAKPOINT: 1024,
  DOCK_MIN_WIDTH: 1040,
  SPLIT_DOCK_MIN_WIDTH: 1440,
  AUTO_DOCK_WIDTH: 1280,
  INSPECTOR_MIN_WIDTH: 300,
  ARTIFACT_MIN_WIDTH: 360,
} as const

export function canDockInspector(opts: {
  stageWidth: number
  isCompactViewport: boolean
  splitSessionActive: boolean
}): boolean {
  if (opts.isCompactViewport) return false
  return opts.stageWidth >= (opts.splitSessionActive ? HUD_LAYOUT.SPLIT_DOCK_MIN_WIDTH : HUD_LAYOUT.DOCK_MIN_WIDTH)
}

export function resolveFloatingHudMode(opts: {
  stageWidth: number
  isCompactViewport: boolean
  splitSessionActive: boolean
  hasSelectedArtifact: boolean
  hasInspectorData: boolean
  hasLivePillSignal?: boolean
  drawerOpen?: boolean
  userPref: HudUserPref
}): {
  mode: HudDisplayMode
  canDock: boolean
  dockedCard: boolean
  pillPopoverAllowed: boolean
  toggleActive: boolean
} {
  const canDock = canDockInspector({
    stageWidth: opts.stageWidth,
    isCompactViewport: opts.isCompactViewport,
    splitSessionActive: opts.splitSessionActive,
  })
  if (opts.hasSelectedArtifact) {
    return {
      mode: 'artifact-stage',
      canDock,
      dockedCard: false,
      pillPopoverAllowed: false,
      toggleActive: true,
    }
  }
  if (!canDock && opts.drawerOpen) {
    return {
      mode: 'floating-card',
      canDock: false,
      dockedCard: false,
      pillPopoverAllowed: false,
      toggleActive: true,
    }
  }
  if (opts.userPref === 'hidden') {
    return {
      mode: 'hidden',
      canDock,
      dockedCard: false,
      pillPopoverAllowed: false,
      toggleActive: false,
    }
  }
  if (canDock && opts.userPref === 'expanded') {
    return {
      mode: 'floating-card',
      canDock: true,
      dockedCard: true,
      pillPopoverAllowed: false,
      toggleActive: true,
    }
  }
  const shouldAutoShowPill = opts.hasLivePillSignal ?? opts.hasInspectorData
  if ((opts.userPref === 'auto' || (!canDock && opts.userPref === 'expanded')) && !shouldAutoShowPill) {
    return {
      mode: 'hidden',
      canDock,
      dockedCard: false,
      pillPopoverAllowed: false,
      toggleActive: false,
    }
  }
  if (!opts.hasInspectorData) {
    return {
      mode: 'hidden',
      canDock,
      dockedCard: false,
      pillPopoverAllowed: false,
      toggleActive: false,
    }
  }
  return {
    mode: 'floating-pill',
    canDock,
    dockedCard: false,
    pillPopoverAllowed: !opts.isCompactViewport,
    toggleActive: false,
  }
}

export type InspectorPersistedPref = 'auto' | 'expanded' | 'collapsed'

export interface InspectorSignals {
  /** 顶栏状态胶囊显示内容：流式、待审批、本轮 Todo / 子代理 / 本轮产物 / 写入中。数据到下一轮 turn_start 才清空。 */
  statusCardSignal: boolean
  /** 底部单行运行态条仅在活跃回合显示（回合完成/历史会话/空闲隐藏）。 */
  liveStripSignal: boolean
  /** 自动停靠的实质信号：Todo >= 2、本轮派发子代理、本轮写入不能自动预览的交付物。 */
  substantiveSignal: boolean
  hasInspectorData: boolean
  /** 头部角标：Todo 总数 > 子代理数 > 产物数，取最高优先一项。 */
  badgeCount: number
  unreadArtifactCount: number
}

export function deriveInspectorSignals(opts: {
  streaming?: boolean
  pendingConfirmCount?: number
  todos: ReadonlyArray<TodoItem>
  subagents: Readonly<Record<string, SubagentLiveItem>>
  outputs: ReadonlyArray<ClassifiedOutputFile>
  liveWrite: LiveWriteBuffer | null
  connectorCount: number
  refCount: number
}): InspectorSignals {
  const subagentList = Object.values(opts.subagents)
  const subagentCount = subagentList.length
  const runningSubagentCount = subagentList.filter((s) => s.status === 'running').length
  const turnOutputs = opts.outputs.filter((o) => o.turnChange !== 'existing')
  const pendingConfirms = opts.pendingConfirmCount ?? 0
  const hasLiveWrite = Boolean(opts.liveWrite?.streaming)
  const statusCardSignal =
    Boolean(opts.streaming) ||
    pendingConfirms > 0 ||
    opts.todos.length > 0 ||
    subagentCount > 0 ||
    turnOutputs.length > 0 ||
    hasLiveWrite
  const liveStripSignal =
    Boolean(opts.streaming) || pendingConfirms > 0 || hasLiveWrite || runningSubagentCount > 0
  return {
    statusCardSignal,
    liveStripSignal,
    // 可预览交付物走产物自动弹出（共用每轮一次机会），这里只算不能预览的交付物（如 Office 文档）。
    substantiveSignal:
      opts.todos.length >= 2 || subagentCount > 0 || turnOutputs.some((o) => o.isDeliverable && !o.canAutoPopPreview),
    hasInspectorData: statusCardSignal || opts.connectorCount > 0 || opts.refCount > 0,
    badgeCount: opts.todos.length || subagentCount || opts.outputs.length,
    unreadArtifactCount: opts.outputs.filter((o) => o.unread).length,
  }
}

/** 宽舞台在直播回合流式期间首个实质信号到来时自动停靠检视台；每轮至多一次，且与产物自动弹出共用这次机会。 */
export function shouldAutoDockInspector(opts: {
  liveTurn: boolean
  streaming: boolean
  substantiveSignal: boolean
  persistedPref: InspectorPersistedPref
  stageWidth: number
  isCompactViewport: boolean
  splitSessionActive: boolean
  rightPaneOpen: boolean
  currentTurnSeq: number
  dismissedTurnSeq: number | null
  autoShownTurnSeq: number | null
}): boolean {
  if (!opts.liveTurn || !opts.streaming || !opts.substantiveSignal || opts.rightPaneOpen) return false
  if (opts.persistedPref !== 'auto' || opts.isCompactViewport) return false
  if (opts.dismissedTurnSeq === opts.currentTurnSeq || opts.autoShownTurnSeq === opts.currentTurnSeq) return false
  return opts.stageWidth >= (opts.splitSessionActive ? HUD_LAYOUT.SPLIT_DOCK_MIN_WIDTH : HUD_LAYOUT.AUTO_DOCK_WIDTH)
}

export function resolveLiveFocusSummary(opts: {
  streaming: boolean
  pendingConfirmCount?: number
  pendingConfirmLabel?: string
  todos: ReadonlyArray<TodoItem>
  subagents: Readonly<Record<string, SubagentLiveItem>>
  timeline: ReadonlyArray<HudPanelToolInput>
  liveWrite: LiveWriteBuffer | null
  outputs: ReadonlyArray<ClassifiedOutputFile>
  describeToolLabel?: (name: string, input: unknown) => string
}): LiveFocusSummary {
  const totalTodos = opts.todos.length
  const completedTodos = opts.todos.filter((t) => t.status === 'completed').length
  const progressPct = totalTodos > 0 ? Math.round((completedTodos / totalTodos) * 100) : null

  const subagentList = Object.values(opts.subagents)
  const runningSubagents = subagentList.filter((s) => s.status === 'running').length
  const errorSubagents = subagentList.filter((s) => s.status === 'error').length

  const turnOutputs = opts.outputs.filter((o) => o.turnChange !== 'existing')
  const turnOutputCount = turnOutputs.length
  const unreadCount = opts.outputs.filter((o) => o.unread).length

  const runningTools = opts.timeline.filter((t) => t.status === 'running')
  const errorTools = opts.timeline.filter((t) => t.status === 'error')
  const lastTool = opts.timeline[opts.timeline.length - 1]
  const inProgressTodo = opts.todos.find((t) => t.status === 'in_progress')
  const pendingConfirms = opts.pendingConfirmCount ?? 0

  let statusKind: LiveFocusSummary['statusKind'] = 'idle'
  if (pendingConfirms > 0) {
    statusKind = 'warning'
  } else if (opts.streaming || runningSubagents > 0 || opts.liveWrite?.streaming) {
    statusKind = 'streaming'
  } else if (
    errorSubagents > 0 ||
    (errorTools.length > 0 && lastTool?.status === 'error' && turnOutputCount === 0)
  ) {
    statusKind = 'error'
  } else if (completedTodos < totalTodos) {
    statusKind = 'warning'
  } else if (
    totalTodos > 0 ||
    subagentList.length > 0 ||
    opts.outputs.length > 0 ||
    opts.timeline.length > 0
  ) {
    statusKind = 'ready'
  }

  let headline = '诊断工作区'
  if (pendingConfirms > 0) {
    const label = opts.pendingConfirmLabel?.trim()
    headline = label ? `等待审批：${label}` : `等待审批 (${pendingConfirms})`
  } else if (opts.liveWrite?.streaming && opts.liveWrite.path) {
    const fileName = opts.liveWrite.path.split('/').pop() ?? opts.liveWrite.path
    headline = `正在写入 ${fileName}`
  } else if (opts.streaming && runningTools.length > 0) {
    const activeTool = runningTools[runningTools.length - 1]
    const label = opts.describeToolLabel
      ? opts.describeToolLabel(activeTool.name, activeTool.input)
      : activeTool.description || activeTool.name
    headline = label || '正在执行诊断步骤'
  } else if (opts.streaming && inProgressTodo) {
    headline = inProgressTodo.activeForm || inProgressTodo.content
  } else if (runningSubagents > 0) {
    const activeSub = subagentList.find((s) => s.status === 'running')
    const detail = activeSub?.description || activeSub?.name
    headline = detail ? `子代理并行取证 · ${detail}` : `子代理并行取证 (${runningSubagents})`
  } else if (opts.streaming) {
    headline = '正在分析与推理'
  } else if (turnOutputCount > 0) {
    const firstOut = turnOutputs[0]
    const fileName = firstOut.path.split('/').pop() ?? firstOut.path
    headline =
      turnOutputCount === 1
        ? `已生成 ${fileName}`
        : `已生成 ${fileName} 等 ${turnOutputCount} 项产物`
  } else if (totalTodos > 0 && completedTodos === totalTodos) {
    headline = `已完成 ${totalTodos} 项步骤`
  } else if (totalTodos > 0) {
    headline = `任务已暂停 · ${completedTodos}/${totalTodos}`
  } else if (subagentList.length > 0) {
    headline =
      errorSubagents > 0
        ? `${errorSubagents} 个子代理异常`
        : `已完成 ${subagentList.length} 项子代理取证`
  } else if (opts.outputs.length > 0) {
    headline = `工作区共 ${opts.outputs.length} 个产物`
  } else if (opts.timeline.length > 0) {
    headline = statusKind === 'error' ? '步骤执行异常' : '诊断工作区就绪'
  }

  let badgeText = '就绪'
  if (totalTodos > 0) {
    badgeText = `${completedTodos}/${totalTodos}`
  } else if (runningSubagents > 0) {
    badgeText = `${runningSubagents} 运行中`
  } else if (turnOutputCount > 0) {
    badgeText = `${turnOutputCount} 产物`
  } else if (opts.outputs.length > 0) {
    badgeText = `${opts.outputs.length} 文件`
  } else if (opts.streaming) {
    badgeText = '进行中'
  }

  return {
    headline,
    badgeText,
    completedTodos,
    totalTodos,
    progressPct,
    statusKind,
    runningSubagents,
    unreadCount,
    turnOutputCount,
  }
}

export function collectTurnArtifactsForMessage(opts: {
  msg: ZhiweiChatMessage
  msgIndex: number
  isLastAssistant: boolean
  classifiedOutputs: ReadonlyArray<ClassifiedOutputFile>
  turnDeliverablesByMsgIdx?: Readonly<Record<number, string[]>>
}): ClassifiedOutputFile[] {
  if (opts.msg.role !== 'assistant' || opts.classifiedOutputs.length === 0) return []

  const targetPaths = new Set<string>()
  collectMessageWritePaths(opts.msg, opts.turnDeliverablesByMsgIdx?.[opts.msgIndex], targetPaths)

  if (opts.isLastAssistant) {
    for (const o of opts.classifiedOutputs) {
      if (o.turnChange !== 'existing' && o.isDeliverable) {
        targetPaths.add(o.path)
      }
    }
  }

  if (targetPaths.size === 0) return []
  return opts.classifiedOutputs.filter((o) => o.isDeliverable && targetPaths.has(o.path))
}
