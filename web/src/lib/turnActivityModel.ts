// 助手回合时间线分段投影与工具活动分类聚合纯函数模型。
// 保持零 React / DOM 依赖，供 InterleavedTurnStream 与 node:test 直接复用。
import type { AssistantBlock } from './sessionListModel.ts'
import { normalizeWorkspacePath } from './aiInspectorModel.ts'

export type ActivityBucketKey =
  | 'cluster_write'
  | 'file_write'
  | 'command'
  | 'metrics'
  | 'logs_events'
  | 'resource_inspect'
  | 'file_read'
  | 'search'
  | 'subagent'
  | 'web'
  | 'skill'
  | 'other'

export interface ActivityStepItem {
  kind: 'tool_group' | 'thinking'
  id: string
  toolIds?: string[]
  text?: string
  thinkingSince?: number
  durationMs?: number
  live?: boolean
}

export type TurnSegment =
  | { id: string; kind: 'prose'; text: string }
  | { id: string; kind: 'thinking_only'; blocks: Extract<AssistantBlock, { kind: 'thinking' }>[] }
  | {
      id: string
      kind: 'activity_group'
      steps: ActivityStepItem[]
      toolIds: string[]
      hasLiveThinking: boolean
      liveThinkingSince?: number
      thinkingDurationMs: number
    }

type ThinkingBlock = Extract<AssistantBlock, { kind: 'thinking' }>
type NonTextBlock = Exclude<AssistantBlock, { kind: 'text' }>

function flushPendingBlocks(pending: NonTextBlock[], startIdx: number): TurnSegment | null {
  if (pending.length === 0) return null

  const hasToolGroup = pending.some((b) => b.kind === 'tool_group')
  if (!hasToolGroup) {
    const thinkingBlocks = pending.filter(
      (b): b is ThinkingBlock => b.kind === 'thinking' && b.text.trim().length > 0,
    )
    if (thinkingBlocks.length === 0) return null
    return {
      id: `thinking-${startIdx}-${thinkingBlocks[0].id}`,
      kind: 'thinking_only',
      blocks: thinkingBlocks,
    }
  }

  const steps: ActivityStepItem[] = []
  const seenToolIds = new Set<string>()
  const toolIds: string[] = []
  let hasLiveThinking = false
  let liveThinkingSince: number | undefined
  let thinkingDurationMs = 0

  for (const b of pending) {
    if (b.kind === 'thinking') {
      if (b.text.trim().length === 0) continue
      if (b.live) {
        hasLiveThinking = true
        if (b.thinkingSince !== undefined) {
          liveThinkingSince = b.thinkingSince
        }
      }
      if (typeof b.durationMs === 'number' && Number.isFinite(b.durationMs)) {
        thinkingDurationMs += b.durationMs
      }
      steps.push({
        kind: 'thinking',
        id: b.id,
        text: b.text,
        thinkingSince: b.thinkingSince,
        durationMs: b.durationMs,
        live: b.live,
      })
      continue
    }

    const groupIds: string[] = []
    for (const tid of b.toolIds) {
      if (!tid) continue
      if (!groupIds.includes(tid)) groupIds.push(tid)
      if (!seenToolIds.has(tid)) {
        seenToolIds.add(tid)
        toolIds.push(tid)
      }
    }

    const lastStep = steps[steps.length - 1]
    if (lastStep?.kind === 'tool_group') {
      const merged = [...(lastStep.toolIds ?? [])]
      for (const tid of groupIds) {
        if (!merged.includes(tid)) merged.push(tid)
      }
      lastStep.toolIds = merged
    } else {
      steps.push({
        kind: 'tool_group',
        id: b.id,
        toolIds: groupIds,
      })
    }
  }

  if (steps.length === 0) return null
  return {
    id: `activity-${startIdx}-${steps[0].id}`,
    kind: 'activity_group',
    steps,
    toolIds,
    hasLiveThinking,
    liveThinkingSince: hasLiveThinking ? liveThinkingSince : undefined,
    thinkingDurationMs,
  }
}

export function projectTurnSegments(blocks: readonly AssistantBlock[]): TurnSegment[] {
  const segments: TurnSegment[] = []
  let pending: NonTextBlock[] = []
  let pendingStartIdx = 0

  for (let i = 0; i < blocks.length; i++) {
    const b = blocks[i]
    if (b.kind === 'text') {
      if (b.text.trim().length === 0) continue
      const flushed = flushPendingBlocks(pending, pendingStartIdx)
      if (flushed) segments.push(flushed)
      pending = []
      segments.push({
        id: `prose-${i}-${b.id}`,
        kind: 'prose',
        text: b.text,
      })
    } else {
      if (pending.length === 0) pendingStartIdx = i
      pending.push(b)
    }
  }

  const tail = flushPendingBlocks(pending, pendingStartIdx)
  if (tail) segments.push(tail)

  return segments
}

export interface ActivityToolInput {
  id: string
  name: string
  input?: unknown
  status: 'running' | 'done' | 'error' | 'denied'
  parentId?: string | null
}

export interface ActivityConfirmInput {
  tool_use_id: string
  name: string
  input?: unknown
  status: 'pending' | 'running' | 'done' | 'error' | 'denied' | 'timeout'
}

export interface ActivityCategoryItem {
  key: ActivityBucketKey
  count: number
  label: string
  priority: number
}

export interface ActivitySummary {
  totalCalls: number
  runningCount: number
  errorCount: number
  deniedCount: number
  pendingConfirmCount: number
  categories: ActivityCategoryItem[]
  hasOverflowCategories: boolean
  modifiedFiles: string[]
  headlinePrefix: '已调用' | '调用了'
  detailText: string
}

const MCP_PREFIX_RE = /^mcp__(kubea|kubernetes|k8s|vm)__/

const CLUSTER_WRITE_TOOLS = new Set([
  'k8s_rollout_restart',
  'k8s_scale_workload',
  'k8s_rollback_workload',
  'k8s_delete_pod',
  'k8s_patch_configmap',
  'k8s_apply_yaml',
  'k8s_prepare_secret_update',
  'send_wecom_notification',
])

const FILE_WRITE_TOOLS = new Set(['Write', 'Edit', 'MultiEdit', 'NotebookEdit'])

const COMMAND_TOOLS = new Set(['Bash', 'host_exec'])

const METRICS_TOOLS = new Set([
  'query_metrics',
  'get_pod_metrics',
  'get_node_metrics',
  'get_slo_status',
  'get_sla_error_details',
  'get_inspection_snapshot',
])

const LOG_TOOLS = new Set(['query_logs', 'get_pod_logs_k8s'])
const EVENT_ALERT_TOOLS = new Set([
  'get_events',
  'get_alert_context',
  'list_active_alerts',
  'list_oom_dumps',
])

const RESOURCE_INSPECT_TOOLS = new Set([
  'get_pod_detail',
  'get_k8s_resource',
  'get_workload_topology',
  'list_hosts',
  'probe_host',
  'list_crds',
  'get_custom_resource',
  'http_probe_readonly',
  'get_secret_metadata',
  'list_wecom_targets',
  'ListMcpResourcesTool',
  'ReadMcpResourceTool',
  'ReadMcpResourceDirTool',
  'ToolSearch',
])

const FILE_READ_TOOLS = new Set(['Read', 'NotebookRead', 'host_file_read'])
const SEARCH_TOOLS = new Set(['Grep', 'Glob'])
const SUBAGENT_TOOLS = new Set(['Task', 'Agent'])
const WEB_TOOLS = new Set(['WebSearch', 'WebFetch'])
const SKILL_TOOLS = new Set(['Skill'])

const K8S_WRITE_VERBS = new Set([
  'delete',
  'create',
  'apply',
  'patch',
  'scale',
  'restart',
  'cordon',
  'uncordon',
  'drain',
])
const K8S_READ_VERBS = new Set(['list', 'get', 'describe', 'top'])

const BUCKET_PRIORITY: Record<Exclude<ActivityBucketKey, 'other'>, number> = {
  cluster_write: 1,
  file_write: 2,
  command: 3,
  metrics: 4,
  logs_events: 5,
  resource_inspect: 6,
  file_read: 7,
  search: 8,
  subagent: 9,
  web: 10,
  skill: 11,
}

type LogsEventsSubKind = 'log' | 'event'

function classifyToolBucket(rawName: string): {
  key: ActivityBucketKey
  logsEventsSubKind?: LogsEventsSubKind
} {
  const name = rawName.trim()
  if (!name) return { key: 'other' }

  if (name.startsWith('mcp__vm__')) {
    return { key: 'metrics' }
  }

  const isK8sMcp = name.startsWith('mcp__kubernetes__') || name.startsWith('mcp__k8s__')
  const short = name.replace(MCP_PREFIX_RE, '')

  if (CLUSTER_WRITE_TOOLS.has(short) || short.startsWith('remediate_')) {
    return { key: 'cluster_write' }
  }
  if (isK8sMcp) {
    const parts = short.split('_').filter(Boolean)
    if (parts.some((p) => K8S_WRITE_VERBS.has(p))) {
      return { key: 'cluster_write' }
    }
    if (parts.includes('exec')) {
      return { key: 'command' }
    }
    if (parts.includes('log') || parts.includes('logs')) {
      return { key: 'logs_events', logsEventsSubKind: 'log' }
    }
    if (parts.includes('events')) {
      return { key: 'logs_events', logsEventsSubKind: 'event' }
    }
    if (parts.some((p) => K8S_READ_VERBS.has(p))) {
      return { key: 'resource_inspect' }
    }
  }

  if (FILE_WRITE_TOOLS.has(short)) return { key: 'file_write' }
  if (COMMAND_TOOLS.has(short)) return { key: 'command' }
  if (METRICS_TOOLS.has(short)) return { key: 'metrics' }
  if (LOG_TOOLS.has(short)) return { key: 'logs_events', logsEventsSubKind: 'log' }
  if (EVENT_ALERT_TOOLS.has(short)) return { key: 'logs_events', logsEventsSubKind: 'event' }
  if (RESOURCE_INSPECT_TOOLS.has(short)) return { key: 'resource_inspect' }
  if (FILE_READ_TOOLS.has(short)) return { key: 'file_read' }
  if (SEARCH_TOOLS.has(short)) return { key: 'search' }
  if (SUBAGENT_TOOLS.has(short)) return { key: 'subagent' }
  if (WEB_TOOLS.has(short)) return { key: 'web' }
  if (SKILL_TOOLS.has(short)) return { key: 'skill' }

  return { key: 'other' }
}

function readInputString(input: unknown, keys: readonly string[]): string {
  if (!input || typeof input !== 'object') return ''
  const rec = input as Record<string, unknown>
  for (const k of keys) {
    const v = rec[k]
    if (typeof v === 'string' && v.trim()) return v.trim()
  }
  return ''
}

function formatCategoryLabel(
  key: Exclude<ActivityBucketKey, 'other'>,
  count: number,
  logCalls: number,
  eventCalls: number,
): string {
  switch (key) {
    case 'cluster_write':
      return `执行 ${count} 项集群操作`
    case 'file_write':
      return `修改 ${count} 个文件`
    case 'command':
      return `执行 ${count} 条命令`
    case 'metrics':
      return `查询 ${count} 项指标`
    case 'logs_events':
      if (logCalls > 0 && eventCalls === 0) return `查看 ${count} 次日志`
      if (eventCalls > 0 && logCalls === 0) return `排查 ${count} 处事件/告警`
      return `排查 ${count} 处日志/事件`
    case 'resource_inspect':
      return `检查 ${count} 项资源`
    case 'file_read':
      return `读取 ${count} 个文件`
    case 'search':
      return `搜索 ${count} 次`
    case 'subagent':
      return `派发 ${count} 个子代理`
    case 'web':
      return `联网检索 ${count} 次`
    case 'skill':
      return `调用 ${count} 项技能`
  }
}

export function summarizeActivityTools(
  tools: readonly ActivityToolInput[],
  confirms: readonly ActivityConfirmInput[],
  isActive: boolean,
): ActivitySummary {
  const toolIdSet = new Set(tools.map((t) => t.id))
  const topTools = tools.filter((t) => !t.parentId || !toolIdSet.has(t.parentId))

  const totalCalls = topTools.length + confirms.length
  const runningCount =
    topTools.filter((t) => t.status === 'running').length +
    confirms.filter((c) => c.status === 'running').length
  const errorCount =
    topTools.filter((t) => t.status === 'error').length +
    confirms.filter((c) => c.status === 'error').length
  const deniedCount =
    topTools.filter((t) => t.status === 'denied').length +
    confirms.filter((c) => c.status === 'denied' || c.status === 'timeout').length
  const pendingConfirmCount = confirms.filter((c) => c.status === 'pending').length

  const counts = new Map<Exclude<ActivityBucketKey, 'other'>, number>()
  const modifiedFileSet = new Set<string>()
  const modifiedFiles: string[] = []
  const readFileSet = new Set<string>()
  let fileWriteCallCount = 0
  let fileReadCallCount = 0
  let logCalls = 0
  let eventCalls = 0

  const recordCall = (name: string, input: unknown) => {
    const { key, logsEventsSubKind } = classifyToolBucket(name)
    if (key === 'other') return

    if (key === 'file_write') {
      fileWriteCallCount += 1
      const raw = readInputString(input, ['file_path', 'notebook_path'])
      if (raw) {
        const norm = normalizeWorkspacePath(raw)
        if (norm && !modifiedFileSet.has(norm)) {
          modifiedFileSet.add(norm)
          modifiedFiles.push(norm)
        }
      }
      return
    }

    if (key === 'file_read') {
      fileReadCallCount += 1
      const raw = readInputString(input, ['file_path', 'notebook_path', 'path'])
      if (raw) {
        const norm = normalizeWorkspacePath(raw) || raw.replace(/\\/g, '/')
        if (norm) readFileSet.add(norm)
      }
      return
    }

    if (key === 'logs_events') {
      if (logsEventsSubKind === 'log') logCalls += 1
      else eventCalls += 1
    }

    counts.set(key, (counts.get(key) ?? 0) + 1)
  }

  for (const t of topTools) recordCall(t.name, t.input)
  for (const c of confirms) recordCall(c.name, c.input)

  if (fileWriteCallCount > 0) {
    counts.set('file_write', modifiedFiles.length > 0 ? modifiedFiles.length : fileWriteCallCount)
  }
  if (fileReadCallCount > 0) {
    counts.set('file_read', readFileSet.size > 0 ? readFileSet.size : fileReadCallCount)
  }

  const allItems: ActivityCategoryItem[] = []
  for (const [key, count] of counts.entries()) {
    if (count <= 0) continue
    allItems.push({
      key,
      count,
      label: formatCategoryLabel(key, count, logCalls, eventCalls),
      priority: BUCKET_PRIORITY[key],
    })
  }

  const pinned = allItems
    .filter((item) => item.key === 'cluster_write' || item.key === 'file_write')
    .toSorted((a, b) => a.priority - b.priority)

  const unpinned = allItems
    .filter((item) => item.key !== 'cluster_write' && item.key !== 'file_write')
    .toSorted((a, b) => {
      if (b.count !== a.count) return b.count - a.count
      return a.priority - b.priority
    })

  const ordered = [...pinned, ...unpinned]
  const categories = ordered.slice(0, 3)
  const hasOverflowCategories = ordered.length > 3
  const headlinePrefix: '已调用' | '调用了' = isActive ? '已调用' : '调用了'
  const detailText =
    categories.map((c) => c.label).join('、') + (hasOverflowCategories ? '等' : '')

  return {
    totalCalls,
    runningCount,
    errorCount,
    deniedCount,
    pendingConfirmCount,
    categories,
    hasOverflowCategories,
    modifiedFiles,
    headlinePrefix,
    detailText,
  }
}
