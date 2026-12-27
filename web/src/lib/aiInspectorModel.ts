// AI 智能右侧检视栏纯函数模型：路径归一化、会话连接器聚合与显隐状态机。
// 保持零 React / DOM 依赖，供 node:test 直接执行单测。

export type ConnectorIconKind =
  | 'web'
  | 'k8s'
  | 'logs'
  | 'metrics'
  | 'alerts'
  | 'diag'
  | 'terminal'
  | 'search'
  | 'skill'
  | 'agent'
  | 'connector'

export interface SessionConnectorItem {
  id: string
  label: string
  iconKind: ConnectorIconKind
  count: number
}

const WRITE_TOOL_NAMES = new Set(['Write', 'Edit', 'MultiEdit', 'NotebookEdit'])

const IGNORED_CONNECTOR_SHORT_NAMES = new Set([
  'Read',
  'Write',
  'Edit',
  'MultiEdit',
  'NotebookEdit',
  'TodoWrite',
  'TaskCreate',
  'TaskUpdate',
  'TaskList',
  'TaskGet',
  'AskUserQuestion',
  'EnterPlanMode',
  'ExitPlanMode',
  'ListMcpResourcesTool',
  'ReadMcpResourceTool',
  'ReadMcpResourceDirTool',
])

export function normalizeWorkspacePath(raw: string): string {
  let s = raw.trim().replace(/\\/g, '/')
  if (s.startsWith('/') || /^[a-zA-Z]:\//.test(s)) {
    // 仅绝对路径带工作区根。兼容旧版 <wid> 与按用户隔离的 users/<uid>/<wid>。
    const marker = '/workspaces/'
    const start = s.indexOf(marker)
    if (start < 0) return ''
    const parts = s.slice(start + marker.length).split('/')
    const depth = parts[0] === 'users' ? 3 : 1
    if (parts.length <= depth || parts.slice(0, depth).some((p) => !p || p === '.' || p === '..')) return ''
    s = parts.slice(depth).join('/')
  } else if (/^[a-zA-Z]:/.test(s)) {
    return ''
  }
  const stack: string[] = []
  for (const seg of s.split('/')) {
    if (!seg || seg === '.') continue
    if (seg === '..') {
      if (stack.length === 0) return ''
      stack.pop()
    } else {
      stack.push(seg)
    }
  }
  return stack.join('/')
}

export function collectEditedPaths(tools: { name: string; input: unknown }[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const t of tools) {
    if (!WRITE_TOOL_NAMES.has(t.name)) continue
    const inp = t.input as { file_path?: string; notebook_path?: string } | null | undefined
    const raw = inp?.file_path ?? inp?.notebook_path ?? ''
    if (!raw) continue
    const rel = normalizeWorkspacePath(raw)
    if (rel && !seen.has(rel)) {
      seen.add(rel)
      out.push(rel)
    }
  }
  return out
}

const DELIVERABLE_EXT_RE = /\.(pdf|docx?|xlsx?|pptx?|html?|md|markdown)$/i
const LATEST_DELIVERABLE_WINDOW_MS = 90_000

function parseOutputMtimeMs(mtime?: string | number): number {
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

/**
 * 将工作区产物按「流式写入中 → 修改时间倒序（最新优先）→ 报告型产物优先于辅助脚本 → 写入逆序」排序，
 * 并标注最新产出的正式报告（isLatest），解决多轮排查后无法分辨最新报告的问题。
 */
export function sortAndAnnotateOutputFiles<
  T extends { path: string; mtime?: string | number; streaming?: boolean },
>(
  items: readonly T[],
  latestTurnPaths?: ReadonlySet<string>,
): Array<T & { isLatest: boolean }> {
  if (items.length === 0) return []
  const indexed = items.map((item, idx) => ({
    item,
    idx,
    mtimeMs: parseOutputMtimeMs(item.mtime),
    isDeliverable: DELIVERABLE_EXT_RE.test(item.path),
  }))

  const sorted = indexed.toSorted((a, b) => {
    const aStream = a.item.streaming ? 1 : 0
    const bStream = b.item.streaming ? 1 : 0
    if (aStream !== bStream) return bStream - aStream
    if (a.mtimeMs !== b.mtimeMs) return b.mtimeMs - a.mtimeMs
    if (a.isDeliverable !== b.isDeliverable) return a.isDeliverable ? -1 : 1
    return b.idx - a.idx
  })

  const deliverables = sorted.filter((x) => x.isDeliverable)
  const pool = deliverables.length > 0 ? deliverables : sorted
  const maxPoolMtime = pool.reduce((mx, x) => Math.max(mx, x.mtimeMs), 0)

  return sorted.map((entry, pos) => {
    let isLatest = false
    if (entry.item.streaming) {
      isLatest = true
    } else if (pool.includes(entry)) {
      if (maxPoolMtime > 0) {
        isLatest = maxPoolMtime - entry.mtimeMs <= LATEST_DELIVERABLE_WINDOW_MS
      } else if (latestTurnPaths && latestTurnPaths.size > 0) {
        isLatest = latestTurnPaths.has(entry.item.path)
      } else {
        isLatest = pos === 0
      }
      if (!isLatest && latestTurnPaths?.has(entry.item.path) && entry.mtimeMs === 0) {
        isLatest = true
      }
    }
    return { ...entry.item, isLatest }
  })
}

function classifyToolConnector(rawName: string): Omit<SessionConnectorItem, 'count'> | null {
  const name = rawName.trim()
  if (!name) return null

  const short = name.replace(/^mcp__[^_]+__/, '')
  if (IGNORED_CONNECTOR_SHORT_NAMES.has(short)) return null

  if (name.startsWith('mcp__kubernetes__') || name.startsWith('mcp__k8s__')) {
    return { id: 'kubernetes', label: 'Kubernetes 集群', iconKind: 'k8s' }
  }

  if (name.startsWith('mcp__vm__')) {
    return { id: 'metrics', label: '指标与 SLO 监控', iconKind: 'metrics' }
  }

  if (name.startsWith('mcp__kubea__')) {
    const rest = name.slice('mcp__kubea__'.length)
    if (rest === 'query_logs') {
      return { id: 'logs', label: '日志检索', iconKind: 'logs' }
    }
    if (
      rest === 'query_metrics' ||
      rest === 'get_pod_metrics' ||
      rest === 'get_node_metrics' ||
      rest === 'get_slo_status'
    ) {
      return { id: 'metrics', label: '指标与 SLO 监控', iconKind: 'metrics' }
    }
    if (rest === 'list_active_alerts' || rest === 'get_alert_context') {
      return { id: 'alerts', label: '告警中心', iconKind: 'alerts' }
    }
    if (
      rest === 'list_hosts' ||
      rest === 'probe_host' ||
      rest === 'host_file_read' ||
      rest === 'host_exec'
    ) {
      return { id: 'host_probe', label: '远程主机探针', iconKind: 'terminal' }
    }
    if (rest.startsWith('remediate_')) {
      return { id: 'remediation', label: '受控自愈动作', iconKind: 'diag' }
    }
    if (rest === 'list_crds' || rest === 'get_custom_resource') {
      return { id: 'kubernetes', label: 'Kubernetes 集群', iconKind: 'k8s' }
    }
    return { id: 'kubea_diag', label: 'KubeZhiwei 运维诊断', iconKind: 'diag' }
  }

  const customMcp = /^mcp__([^_]+)__/.exec(name)
  if (customMcp) {
    const server = customMcp[1]
    return { id: `mcp:${server}`, label: server, iconKind: 'connector' }
  }

  if (name === 'WebSearch' || name === 'WebFetch') {
    return { id: 'web_search', label: '联网搜索', iconKind: 'web' }
  }
  if (name === 'Bash') {
    return { id: 'bash', label: '工作区终端', iconKind: 'terminal' }
  }
  if (name === 'Grep' || name === 'Glob') {
    return { id: 'workspace_search', label: '工作区检索', iconKind: 'search' }
  }
  if (name === 'Skill') {
    return { id: 'skills', label: '诊断技能手册', iconKind: 'skill' }
  }
  if (name === 'Task' || name === 'Agent') {
    return { id: 'subagent', label: '子代理协同', iconKind: 'agent' }
  }

  return null
}

/**
 * 将当前会话内调用过的工具与激活技能聚合为去重的「上下文 · 连接器」列表（保持首次出现顺序）。
 */
export function collectSessionConnectors(
  toolNames: string[],
  activatedSkills: string[] = [],
): SessionConnectorItem[] {
  const map = new Map<string, SessionConnectorItem>()

  const bump = (spec: Omit<SessionConnectorItem, 'count'>) => {
    const prev = map.get(spec.id)
    if (prev) {
      prev.count += 1
    } else {
      map.set(spec.id, { ...spec, count: 1 })
    }
  }

  for (const s of activatedSkills) {
    if (s.trim()) {
      bump({ id: 'skills', label: '诊断技能手册', iconKind: 'skill' })
    }
  }

  for (const name of toolNames) {
    const spec = classifyToolConnector(name)
    if (spec) bump(spec)
  }

  return [...map.values()]
}

export interface InspectorVisibilityInput {
  isCompactViewport: boolean
  hasArtifactPreview: boolean
  hasInspectorData: boolean
  rightPaneOpen: boolean
  manualEmptyOpen: boolean
}

export interface InspectorVisibilityState {
  /** 桌面端主对话右侧独立分卡检视列是否展示 */
  desktopRailOpen: boolean
  /** SplitWorkbench 右栏（桌面单文件预览 或 窄屏抽屉）是否打开 */
  splitPaneRightOpen: boolean
  /** 顶栏右侧检视开关按钮是否处于激活态 */
  toggleActive: boolean
}

export function computeInspectorVisibility({
  isCompactViewport,
  hasArtifactPreview,
  hasInspectorData,
  rightPaneOpen,
  manualEmptyOpen,
}: InspectorVisibilityInput): InspectorVisibilityState {
  if (isCompactViewport) {
    return {
      desktopRailOpen: false,
      splitPaneRightOpen: rightPaneOpen,
      toggleActive: rightPaneOpen,
    }
  }
  if (hasArtifactPreview) {
    return {
      desktopRailOpen: false,
      splitPaneRightOpen: rightPaneOpen,
      toggleActive: rightPaneOpen,
    }
  }
  const desktopRailOpen = hasInspectorData ? rightPaneOpen : manualEmptyOpen
  return {
    desktopRailOpen,
    splitPaneRightOpen: false,
    toggleActive: desktopRailOpen,
  }
}

export interface InspectorTodoItem {
  content: string
  status: 'pending' | 'in_progress' | 'completed'
  activeForm?: string
}

export interface SessionHistoryMessageForTodos {
  role: 'user' | 'assistant'
  text?: string
  tools?: { id?: string; name: string; input: unknown }[]
  results?: { tool_use_id?: string; is_error?: boolean; preview?: string }[]
}

const TASK_MGMT_TOOL_NAMES = new Set([
  'TaskCreate',
  'TaskUpdate',
  'TaskList',
  'TaskGet',
  'TodoWrite',
])

interface InternalRestoredTask extends InspectorTodoItem {
  id: string
  turnSeq: number
  sessionSeq: number
  synthetic?: boolean
}

function findRestoredTask(
  items: InternalRestoredTask[],
  rawTaskId: unknown,
  preferTurnLocal: boolean,
): { target: InternalRestoredTask | undefined; detectedTurnLocal: boolean } {
  const rawStr = String(rawTaskId ?? '').trim()
  const hasHash = rawStr.startsWith('#')
  const raw = rawStr.replace(/^#/, '')
  if (!raw) return { target: undefined, detectedTurnLocal: preferTurnLocal }
  const num = Number(raw)
  const firstSessionSeq = items.length > 0 ? items[0].sessionSeq : 1
  const detectedTurnLocal =
    preferTurnLocal || (!hasHash && Number.isFinite(num) && num > 0 && num < firstSessionSeq)

  if (!hasHash && detectedTurnLocal && Number.isFinite(num) && num > 0) {
    const target =
      items.find((x) => x.turnSeq === num) ??
      items.find((x) => x.id === raw) ??
      items.find((x) => x.sessionSeq === num)
    return { target, detectedTurnLocal }
  }

  const byId = items.find((x) => x.id === raw)
  if (byId) return { target: byId, detectedTurnLocal }
  if (Number.isFinite(num) && num > 0) {
    const bySessionSeq = items.find((x) => x.sessionSeq === num)
    if (bySessionSeq) return { target: bySessionSeq, detectedTurnLocal }
    const byTurnSeq = items.find((x) => x.turnSeq === num)
    if (byTurnSeq) return { target: byTurnSeq, detectedTurnLocal }
  }
  return { target: undefined, detectedTurnLocal }
}

const DENIED_TOOL_PREVIEW_RE =
  /用户拒绝了该操作|未在\s*\d+\s*分钟内确认|操作已自动取消|会话已中断，操作已取消|用户跳过了该提问|当前处于免打扰模式|doesn't want to proceed with this tool use|tool use was rejected|禁止写入工作区以外的路径/i
const TIMEOUT_TOOL_PREVIEW_RE = /未在\s*\d+\s*分钟内确认|操作已自动取消/

export function isDeniedToolPreview(preview?: string): boolean {
  return Boolean(preview && DENIED_TOOL_PREVIEW_RE.test(preview))
}

export function isTimeoutToolPreview(preview?: string): boolean {
  return Boolean(preview && TIMEOUT_TOOL_PREVIEW_RE.test(preview))
}

export interface RestoredSessionTodosResult {
  todos: InspectorTodoItem[]
  source: 'todo_write' | 'legacy_task' | null
}

/**
 * 从会话历史消息还原当前轮（最后一轮用户提问）的右侧「进度」任务列表及来源类型。
 * 规则：
 * 1. 每逢新一轮真实用户消息（非 tool_result 载体）立即清空上一轮任务，仅展示最新一轮任务；
 * 2. 显式 TodoWrite 全量快照严格保持原始状态（含 pending/in_progress/空数组），绝不自动完成或合成 in_progress；
 * 3. 旧版 TaskCreate/TaskUpdate 兼容增量更新（支持 CLI #N、轮内 1..K、跨轮累计序号三路匹配）与未收口推进。
 */
export function restoreSessionTodosDetailed(
  messages: SessionHistoryMessageForTodos[],
  opts?: { isStreaming?: boolean },
): RestoredSessionTodosResult {
  const resultPreviewByToolId = new Map<string, string>()
  for (const m of messages) {
    for (const r of m.results ?? []) {
      if (r.tool_use_id && typeof r.preview === 'string') {
        resultPreviewByToolId.set(r.tool_use_id, r.preview)
      }
    }
  }

  const realToolIds = new Set<string>()
  let sessionNextSeq = 0
  let turnItems: InternalRestoredTask[] = []
  let turnTodoSource: 'todo_write' | 'legacy_task' | null = null
  let hasRealToolCalls = false
  let hasExplicitCompletedOrInProgress = false
  let hasCompletedRealToolSinceAdvance = false
  let hasPostTaskConclusionText = false
  let hasUnrecoveredDenial = false
  let usedTurnLocalIndexing = false

  for (const m of messages) {
    const isToolResultCarrier =
      m.role === 'user' && Array.isArray(m.results) && m.results.length > 0
    if (m.role === 'user' && !isToolResultCarrier) {
      if (!m.text?.trim()) continue
      turnItems = []
      turnTodoSource = null
      hasRealToolCalls = false
      hasExplicitCompletedOrInProgress = false
      hasCompletedRealToolSinceAdvance = false
      hasPostTaskConclusionText = false
      hasUnrecoveredDenial = false
      usedTurnLocalIndexing = false
      continue
    }

    if (m.role === 'user' && isToolResultCarrier) {
      for (const r of m.results ?? []) {
        if (r.tool_use_id && !realToolIds.has(r.tool_use_id)) continue
        if (!r.is_error) {
          if (turnItems.some((x) => x.status === 'in_progress' && x.synthetic)) {
            hasCompletedRealToolSinceAdvance = true
          }
          hasUnrecoveredDenial = false
        } else if (isDeniedToolPreview(r.preview)) {
          hasUnrecoveredDenial = true
        }
      }
      continue
    }

    if (m.role !== 'assistant') continue

    const tools = m.tools ?? []
    const msgHasExplicitTaskUpdate = tools.some(
      (x) => x.name === 'TaskUpdate' || x.name === 'TodoWrite',
    )

    for (let toolIdx = 0; toolIdx < tools.length; toolIdx++) {
      const t = tools[toolIdx]
      if (t.name === 'TodoWrite') {
        const inp = t.input as { todos?: unknown[] } | null | undefined
        if (Array.isArray(inp?.todos)) {
          turnTodoSource = 'todo_write'
          turnItems = inp.todos
            .filter((x): x is Record<string, unknown> => Boolean(x && typeof x === 'object'))
            .map((x, idx) => {
              const st = String(x.status ?? 'pending')
              const status: InspectorTodoItem['status'] =
                st === 'in_progress' || st === 'completed' ? st : 'pending'
              if (status === 'in_progress' || status === 'completed') {
                hasExplicitCompletedOrInProgress = true
              }
              const seq = ++sessionNextSeq
              return {
                id: String(seq),
                turnSeq: idx + 1,
                sessionSeq: seq,
                content: String(x.content ?? ''),
                status,
                activeForm: typeof x.activeForm === 'string' ? x.activeForm : undefined,
              }
            })
            .filter((x) => x.content.trim().length > 0)
          hasCompletedRealToolSinceAdvance = false
        }
      } else if (t.name === 'TaskCreate') {
        if (turnTodoSource !== 'todo_write') turnTodoSource = 'legacy_task'
        const inp = (t.input ?? {}) as Record<string, unknown>
        const subject = String(inp.subject ?? inp.description ?? '').trim()
        if (subject) {
          const seq = ++sessionNextSeq
          const turnSeq = turnItems.length + 1
          const preview = t.id ? resultPreviewByToolId.get(t.id) : undefined
          const match = preview ? /Task #(\d+)/i.exec(preview) : null
          if (match) {
            sessionNextSeq = Math.max(sessionNextSeq, Number(match[1]))
          }
          const cliId = match ? match[1] : String(seq)
          const activeForm =
            typeof inp.activeForm === 'string' && inp.activeForm.trim()
              ? inp.activeForm.trim()
              : undefined
          turnItems.push({
            id: cliId,
            turnSeq,
            sessionSeq: seq,
            content: subject,
            status: 'pending',
            activeForm,
          })
        }
      } else if (t.name === 'TaskUpdate') {
        if (turnTodoSource !== 'todo_write') turnTodoSource = 'legacy_task'
        const inp = (t.input ?? {}) as Record<string, unknown>
        const { target, detectedTurnLocal } = findRestoredTask(
          turnItems,
          inp.taskId,
          usedTurnLocalIndexing,
        )
        usedTurnLocalIndexing = detectedTurnLocal
        if (target) {
          const st = String(inp.status ?? '')
          if (st === 'deleted') {
            const idx = turnItems.indexOf(target)
            if (idx >= 0) turnItems.splice(idx, 1)
          } else {
            if (st === 'pending' || st === 'in_progress' || st === 'completed') {
              target.status = st
              target.synthetic = false
              if (st === 'in_progress' || st === 'completed') {
                hasExplicitCompletedOrInProgress = true
              }
            }
            if (typeof inp.subject === 'string' && inp.subject.trim()) {
              target.content = inp.subject.trim()
            }
            if (typeof inp.activeForm === 'string' && inp.activeForm.trim()) {
              target.activeForm = inp.activeForm.trim()
            }
          }
          hasCompletedRealToolSinceAdvance = false
        }
      } else if (!TASK_MGMT_TOOL_NAMES.has(t.name)) {
        hasRealToolCalls = true
        if (t.id) realToolIds.add(t.id)
        if (turnTodoSource === 'todo_write') continue
        const hasLaterExplicitTaskUpdate = tools
          .slice(toolIdx + 1)
          .some((x) => x.name === 'TaskUpdate' || x.name === 'TodoWrite')
        if (turnItems.length > 0) {
          if (!hasLaterExplicitTaskUpdate && !turnItems.some((x) => x.status === 'in_progress')) {
            const nextPending = turnItems.find((x) => x.status === 'pending')
            if (nextPending) {
              nextPending.status = 'in_progress'
              nextPending.synthetic = true
              hasCompletedRealToolSinceAdvance = false
            }
          } else if (!msgHasExplicitTaskUpdate && hasCompletedRealToolSinceAdvance) {
            const activeSynthetics = turnItems.filter(
              (x) => x.status === 'in_progress' && x.synthetic,
            )
            const nextPending = turnItems.find((x) => x.status === 'pending')
            if (activeSynthetics.length > 0 && nextPending) {
              for (const s of activeSynthetics) {
                s.status = 'completed'
                s.synthetic = false
              }
              nextPending.status = 'in_progress'
              nextPending.synthetic = true
              hasCompletedRealToolSinceAdvance = false
            }
          }
        }
      }
    }

    if (turnItems.length > 0 && m.text?.trim()) {
      const onlyTaskCreateInMsg =
        (m.tools?.length ?? 0) > 0 && (m.tools ?? []).every((t) => t.name === 'TaskCreate')
      if (!onlyTaskCreateInMsg) {
        hasPostTaskConclusionText = true
      }
    }
  }

  if (turnTodoSource !== 'todo_write' && !opts?.isStreaming && turnItems.length > 0) {
    const turnProgressed =
      hasRealToolCalls || hasExplicitCompletedOrInProgress || hasPostTaskConclusionText
    if (turnProgressed && !hasUnrecoveredDenial) {
      for (const item of turnItems) {
        if (item.status === 'pending' || item.status === 'in_progress') {
          item.status = 'completed'
          item.synthetic = false
        }
      }
    } else {
      for (const item of turnItems) {
        if (item.status === 'in_progress' && item.synthetic) {
          item.status = 'pending'
          item.synthetic = false
        }
      }
    }
  }

  return {
    todos: turnItems.map(({ content, status, activeForm }) => ({
      content,
      status,
      ...(activeForm ? { activeForm } : {}),
    })),
    source: turnTodoSource,
  }
}

export function restoreSessionTodos(
  messages: SessionHistoryMessageForTodos[],
  opts?: { isStreaming?: boolean },
): InspectorTodoItem[] {
  return restoreSessionTodosDetailed(messages, opts).todos
}

export interface SettledToolEntry {
  id: string
  name: string
  input: unknown
  status: 'running' | 'done' | 'error' | 'denied'
  preview?: string
  truncated?: boolean
  fullLen?: number
  deniedReason?: string
  parentId?: string | null
  subagentType?: string
  description?: string
  childText?: string
  startedAt?: number
  endedAt?: number
  durationMs?: number
  hostExecTier0AutoApproved?: boolean
}

export interface PendingConfirmEntry {
  tool_use_id: string
  turnId?: string
  name: string
  input: unknown
  status: 'pending' | 'running' | 'done' | 'error' | 'denied' | 'timeout'
  startedAt?: number
  execStartedAt?: number
  durationMs?: number
  timeoutMs?: number
  preview?: string
  truncated?: boolean
  fullLen?: number
  singleApprovalOnly?: boolean
  riskWarning?: string
  shellInspection?: Record<string, unknown>
  grayzoneReason?: string
}

/**
 * 将已决策（批准/拒绝/超时）的独立审批卡片从 confirms 移除并折叠并入 tools 时间线。
 */
export function settleConfirmInMessage<
  M extends { tools: SettledToolEntry[]; confirms: PendingConfirmEntry[] },
>(
  m: M,
  id: string,
  decision: 'allow' | 'allow_always' | 'deny' | 'timeout',
  at = Date.now(),
  reason?: string,
  answers?: Record<string, string>,
  expectedTurnId?: string | null,
): M {
  const normExpected = typeof expectedTurnId === 'string' && expectedTurnId.trim() ? expectedTurnId.trim() : null
  const cf = m.confirms.find((c) => {
    if (c.tool_use_id !== id) return false
    if (normExpected && c.turnId && c.turnId !== normExpected) return false
    return true
  })
  if (!cf || cf.status !== 'pending') return m
  const nextConfirms = m.confirms.filter((c) => c !== cf)
  const isApproved = decision === 'allow' || decision === 'allow_always'
  const nextInput =
    isApproved &&
    answers !== undefined &&
    cf.input &&
    typeof cf.input === 'object' &&
    !Array.isArray(cf.input)
      ? { ...(cf.input as Record<string, unknown>), answers }
      : cf.input
  const cleanReason = reason?.trim()
  const mergedTool: SettledToolEntry = {
    id: cf.tool_use_id,
    name: cf.name,
    input: nextInput,
    status: isApproved ? 'running' : 'denied',
    startedAt: isApproved ? at : cf.startedAt,
    preview: isApproved
      ? undefined
      : decision === 'deny'
        ? cleanReason
          ? `已拒绝（${cleanReason}），未执行`
          : '已拒绝，未执行'
        : '确认超时，未执行',
    deniedReason: isApproved
      ? undefined
      : decision === 'deny'
        ? cleanReason
          ? `已人工拒绝：${cleanReason}`
          : '已人工拒绝'
        : '确认超时',
  }
  const nextTools = m.tools.some((t) => t.id === id)
    ? m.tools.map((t) => (t.id === id ? { ...t, ...mergedTool } : t))
    : [...m.tools, mergedTool]
  return { ...m, confirms: nextConfirms, tools: nextTools }
}

/**
 * 将 tool_call_result 合并入消息的 tools/confirms，确保已拒绝/确认超时的条目保持 'denied' 状态而不被覆盖为 'error'。
 */
export function applyToolCallResultToMessage<
  M extends { tools: SettledToolEntry[]; confirms: PendingConfirmEntry[] },
>(
  m: M,
  data: {
    tool_use_id?: string
    is_error?: boolean
    preview?: string
    truncated?: boolean
    full_len?: number
  },
  nowMs?: number,
): M {
  const tid = data.tool_use_id ?? ''
  const isDenied = Boolean(data.is_error && isDeniedToolPreview(data.preview))
  const isTimeout = Boolean(isDenied && isTimeoutToolPreview(data.preview))
  const computeTiming = (startedAt?: number) => {
    if (typeof nowMs !== 'number' || !Number.isFinite(nowMs)) return {}
    const durationMs =
      typeof startedAt === 'number' && Number.isFinite(startedAt) && nowMs >= startedAt
        ? Math.round(nowMs - startedAt)
        : undefined
    return { endedAt: nowMs, ...(durationMs !== undefined ? { durationMs } : {}) }
  }

  const matchedConfirm = m.confirms.find((c) => c.tool_use_id === tid)
  if (matchedConfirm) {
    const startTs = matchedConfirm.execStartedAt ?? matchedConfirm.startedAt
    const mergedTool: SettledToolEntry = {
      id: matchedConfirm.tool_use_id,
      name: matchedConfirm.name,
      input: matchedConfirm.input,
      status: isDenied ? 'denied' : data.is_error ? 'error' : 'done',
      startedAt: startTs,
      ...computeTiming(startTs),
      preview: data.preview ?? '',
      truncated: data.truncated,
      fullLen: data.full_len,
      deniedReason: isDenied ? (isTimeout ? '确认超时' : '已人工拒绝') : undefined,
    }
    const nextConfirms = m.confirms.filter((c) => c.tool_use_id !== tid)
    const nextTools = m.tools.some((t) => t.id === tid)
      ? m.tools.map((t) => (t.id === tid ? { ...t, ...mergedTool } : t))
      : [...m.tools, mergedTool]
    return { ...m, confirms: nextConfirms, tools: nextTools }
  }

  return {
    ...m,
    tools: m.tools.map((t) => {
      if (t.id !== tid) return t
      const timing = computeTiming(t.startedAt)
      if (t.status === 'denied' || isDenied) {
        return {
          ...t,
          ...timing,
          status: 'denied' as const,
          preview: data.preview || t.preview,
          truncated: data.truncated,
          fullLen: data.full_len,
          deniedReason: t.deniedReason || (isTimeout ? '确认超时' : '已人工拒绝'),
        }
      }
      return {
        ...t,
        ...timing,
        status: data.is_error ? ('error' as const) : ('done' as const),
        preview: data.preview ?? '',
        truncated: data.truncated,
        fullLen: data.full_len,
      }
    }),
  }
}

function normalizeUserPromptForMatch(text: string): string {
  return text
    .replace(/^\[当前用户选中的集群上下文:\s*[^\]]*\]\s*\n*/, '')
    .replace(/\n\n\[用户已上传附件到当前会话工作目录[\s\S]*$/, '')
    .trim()
}

export function doesUserMsgMatchTurnStart(
  existingUserText: string,
  turnStartMessage: string,
): boolean {
  const a = normalizeUserPromptForMatch(existingUserText)
  const b = normalizeUserPromptForMatch(turnStartMessage)
  return Boolean(a && b && (a === b || a.startsWith(b) || b.startsWith(a)))
}

/**
 * 处理 SSE turn_start 事件：若 loadSession 已从 transcript 加载了同一轮的尾部 [user, assistant]（或 [user]），
 * 在 attachTo 重放流式事件前原地重置最后一轮 assistant 槽位，避免在 10 分钟 turnRetain 窗口内刷出重复回合。
 */
export function applyTurnStartToMessages<
  M extends {
    turnId?: string
    streaming?: boolean
    role: 'user' | 'assistant'
    text: string
  },
>(
  ms: M[],
  turnStartMessage: string,
  at: number,
  makeUserMsg: (text: string) => M,
  makeAssistantMsg: (at: number) => M,
  turnId?: string | null,
): M[] {
  // 回放从原始提问开始，同一 turn_id 的后缀还可能包含多轮已消费的插话和追问。
  if (turnId && ms.at(-1)?.turnId === turnId) {
    let start = ms.length - 1
    while (start > 0 && ms[start - 1].turnId === turnId) start--
    const first = ms[start]
    const prompt = turnStartMessage || (first.role === 'user' ? first.text : '')
    return [...ms.slice(0, start), makeUserMsg(prompt), makeAssistantMsg(at)]
  }
  if (
    ms.length >= 2 &&
    ms[ms.length - 2].role === 'user' &&
    ms[ms.length - 1].role === 'assistant' &&
    (!turnId || ms[ms.length - 1].turnId === turnId || (!ms[ms.length - 1].turnId && ms[ms.length - 1].streaming)) &&
    doesUserMsgMatchTurnStart(ms[ms.length - 2].text, turnStartMessage)
  ) {
    const updatedUser: M = turnStartMessage
      ? { ...ms[ms.length - 2], text: turnStartMessage }
      : ms[ms.length - 2]
    return [...ms.slice(0, -2), updatedUser, makeAssistantMsg(at)]
  }
  if (
    ms.length >= 1 &&
    ms[ms.length - 1].role === 'user' &&
    (!turnId || !ms[ms.length - 1].turnId || ms[ms.length - 1].turnId === turnId) &&
    doesUserMsgMatchTurnStart(ms[ms.length - 1].text, turnStartMessage)
  ) {
    const updatedUser: M = turnStartMessage
      ? { ...ms[ms.length - 1], text: turnStartMessage }
      : ms[ms.length - 1]
    return [...ms.slice(0, -1), updatedUser, makeAssistantMsg(at)]
  }
  return [...ms, makeUserMsg(turnStartMessage), makeAssistantMsg(at)]
}


