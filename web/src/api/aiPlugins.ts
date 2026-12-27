// 知微台 P1/P2 插件目录、会话能力、斜杠命令、受管归档回查、定向插话、子代理任务/审查 API。
// 统一复用 ./client.ts 的信封解包与 ./auth.ts 的鉴权头，不修改近上限的 ./ai.ts。
import { authHeaders, redirectOnUnauthorized } from './auth.ts'
import { ApiError, rawGet, rawSend } from './client.ts'
import type { SteerMode } from './aiHarness.ts'

// ===== 内置插件目录与配置 =====
export interface AgentPluginMeta {
  plugin_id: string
  display_name: string
  description: string
  category: string
  default_enabled: boolean
  locked_enabled?: boolean
  user_visible: boolean
  slash_commands: string[]
  sidecar_min_version: string
  allowed_config_keys?: string[]
}

export interface AgentPluginView extends AgentPluginMeta {
  enabled: boolean
  config: Record<string, unknown>
  revision: number
  updated_by?: string
  updated_at?: string
}

export interface AgentPluginListResponse {
  plugins: AgentPluginView[]
  sidecar_compat: {
    min_version: string
    protocol: string
  }
}

export interface AgentPluginUpdateRequest {
  enabled: boolean
  config?: Record<string, unknown>
  expected_revision?: number
}

export const listAgentPlugins = () =>
  rawGet<AgentPluginListResponse>('/api/agent/plugins')

export const updateAgentPlugin = (id: string, body: AgentPluginUpdateRequest) =>
  rawSend<AgentPluginView>('PUT', `/api/agent/plugins/${encodeURIComponent(id)}`, body)

// ===== 会话能力与服务端斜杠命令 =====
export interface AgentSlashCommandInfo {
  name: string
  usage: string
  description: string
  available: boolean
}

export interface AgentVisiblePluginInfo {
  plugin_id: string
  display_name: string
  category: string
  description: string
  enabled: boolean
  slash_commands: string[]
}

export interface AgentSessionCapabilitiesResponse {
  session_id: string
  slash_commands: AgentSlashCommandInfo[]
  plugins: AgentVisiblePluginInfo[]
  allowed_permission_modes?: string[]
  allow_platform_shell?: boolean
  has_write_tools?: boolean
  effective_role_summary?: string
  authorized_namespaces?: string[]
  all_namespaces?: boolean
  host_exec_policy?: 'none' | 'readonly' | 'operate' | string
  host_exec_tier0_policy?: 'auto_approve' | 'session_once' | 'always_ask' | string
  allowed_mcp_tools?: string[]
}

export interface AgentGlobalCapabilitiesResponse {
  allowed_permission_modes?: string[]
  allow_platform_shell?: boolean
  has_write_tools?: boolean
  effective_role_summary?: string
  authorized_namespaces?: string[]
  all_namespaces?: boolean
  host_exec_policy?: 'none' | 'readonly' | 'operate' | string
  host_exec_tier0_policy?: 'auto_approve' | 'session_once' | 'always_ask' | string
  allowed_mcp_tools?: string[]
}

export const getAgentCapabilities = (cluster?: string) =>
  rawGet<AgentGlobalCapabilitiesResponse>(
    '/api/agent/capabilities',
    cluster?.trim() ? { cluster: cluster.trim() } : undefined,
  )

export interface AgentSessionCommandRequest {
  command: string
  args?: string
  request_id?: string
}

export interface AgentSessionCommandResponse {
  session_id?: string
  command?: string
  request_id?: string
  handled_by?: string
  summary: string
  data: unknown
}

export const getSessionCapabilities = (sessionId: string) =>
  rawGet<AgentSessionCapabilitiesResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/capabilities`,
  )

export const executeSessionCommand = (sessionId: string, body: AgentSessionCommandRequest) =>
  rawSend<AgentSessionCommandResponse>(
    'POST',
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/commands`,
    body,
  )

// ===== 受管归档受限回查 =====
export interface ArtifactRecallRequest {
  ref_id: string
  keyword?: string
  offset?: number
  limit?: number
}

export interface ArtifactRecallResponse {
  ref_id: string
  source_tool: string
  kind: string
  content: string
  offset: number
  next_offset: number | null
  returned_bytes: number
  total_bytes: number
  source_truncated: boolean
  sha256: string
  expires_at: string
}

export const recallSessionArchive = (sessionId: string, body: ArtifactRecallRequest) =>
  rawSend<ArtifactRecallResponse>(
    'POST',
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/archives/recall`,
    body,
  )

export function isArchiveForbiddenError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 403
}

export function isArchiveNotFoundError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 404
}

export function isArchiveGoneError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 410
}

// ===== 定向子代理插话（支持 target_task_id 与 409 task_not_active） =====
export interface SteerSessionRequest {
  session_id: string
  turn_id?: string
  message: string
  mode: SteerMode
  target_task_id?: string
}

export class TargetedSteerError extends ApiError {
  constructor(message: string, status: number, code?: string) {
    super(message, status, code)
    this.name = 'TargetedSteerError'
  }
}

export function isTaskNotActiveError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const e = err as { status?: number; code?: string; message?: string }
  if (e.code === 'task_not_active') return true
  return e.status === 409 && typeof e.message === 'string' && e.message.includes('task_not_active')
}

export async function steerSession(body: SteerSessionRequest): Promise<void> {
  const resp = await fetch('/api/agent/chat/steer', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json', ...authHeaders() },
    body: JSON.stringify(body),
  })
  if (resp.ok) return

  redirectOnUnauthorized(resp.status)
  let message = `请求失败 (${resp.status})`
  let code: string | undefined
  try {
    const raw = (await resp.json()) as {
      msg?: unknown
      error?: unknown
      code?: unknown
      data?: { error?: unknown; code?: unknown }
    }
    if (typeof raw?.error === 'string' && raw.error) code = raw.error
    else if (typeof raw?.code === 'string' && raw.code) code = raw.code
    else if (typeof raw?.data?.error === 'string' && raw.data.error) code = raw.data.error
    else if (typeof raw?.data?.code === 'string' && raw.data.code) code = raw.data.code
    if (typeof raw?.msg === 'string' && raw.msg.trim()) message = raw.msg.trim()
    else if (code === 'task_not_active') message = '目标子代理已结束或不存在，草稿已保留，未转发至主代理'
    else if (code === 'turn_mismatch') message = '目标回合已切换或结束，草稿已保留'
    else if (code === 'steer_unavailable') message = '当前回合暂不可插话或排队追问'
    else if (code === 'harness_unsupported') message = '当前会话引擎不支持定向插话'
  } catch {
    /* 非 JSON 错误体 */
  }
  throw new TargetedSteerError(message, resp.status, code)
}

export { recordExperienceFeedback as recordExperienceReference } from './aiMemory.ts'

// ===== 子代理任务与证据审查记录 =====
export interface AgentSubagentTaskRecord {
  task_id: string
  session_id: string
  turn_id: string
  parent_task_id?: string
  subagent_type: string
  depends_on?: string[]
  status: 'queued' | 'running' | 'verifying' | 'fallback' | 'completed' | 'failed' | 'stopped' | string
  evidence_refs?: string[]
  usage?: {
    total_tokens?: number
    tool_uses?: number
    duration_ms?: number
    cost_usd?: number
    cost_amount?: number
    cost_currency?: string
  }
  artifact_key?: string
  error_msg?: string
  created_at?: string
  updated_at?: string
}

export interface AgentEvidenceReviewRecord {
  review_id: string
  session_id: string
  turn_id: string
  target_kind: string
  content_sha256: string
  verdict: 'pass' | 'revise' | 'insufficient' | string
  findings?: unknown[]
  evidence_refs?: string[]
  revision?: number
  created_at?: string
}

export async function listSessionTasks(sessionId: string): Promise<AgentSubagentTaskRecord[]> {
  const data = await rawGet<{ items?: AgentSubagentTaskRecord[] } | AgentSubagentTaskRecord[]>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/tasks`,
  )
  if (Array.isArray(data)) return data
  return Array.isArray(data?.items) ? data.items : []
}

export async function listSessionReviews(sessionId: string): Promise<AgentEvidenceReviewRecord[]> {
  const data = await rawGet<{ items?: AgentEvidenceReviewRecord[] } | AgentEvidenceReviewRecord[]>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/reviews`,
  )
  if (Array.isArray(data)) return data
  return Array.isArray(data?.items) ? data.items : []
}

// ===== 纯解析守卫（斜杠命令与归档引用 ID） =====
export interface ParsedLeadingSlash {
  command: string
  args: string
  query: string
}

const LEADING_SLASH_RE = /^\/([a-zA-Z0-9_-]*)(?:\s+([\s\S]*))?$/

/**
 * 仅解析用户输入框中显式以单个 `/` 开头的命令草稿。
 * `!` 终端直连模式、双斜杠 `//` 路径/注释及普通正文一律返回 null。
 */
export function parseLeadingSlashInput(value: string): ParsedLeadingSlash | null {
  if (!value) return null
  const trimmed = value.trimStart()
  if (!trimmed.startsWith('/') || trimmed.startsWith('//') || trimmed.startsWith('!')) return null
  const match = trimmed.match(LEADING_SLASH_RE)
  if (!match) return null
  const command = match[1] ?? ''
  const args = (match[2] ?? '').trim()
  return { command, args, query: command.toLowerCase() }
}

export interface ArchivedRefCandidate {
  refId: string
  sourceTool?: string
}

export interface ToolRefLike {
  name?: string
  preview?: string
  input?: unknown
  ref_id?: string
}

const VALID_REF_ID_RE = /^[a-zA-Z0-9_-]{4,64}$/
const REF_ID_MARKER_RE = /\bref_id=([a-zA-Z0-9_-]{4,64})\b/g

/**
 * 从工具调用记录的结构化字段或服务端规范标记 `ref_id=...` 中提取受管归档 ID。
 * 拒绝任何路径形式字符，按 ref_id 去重。
 */
export function extractArchivedRefsFromTools(tools: ReadonlyArray<ToolRefLike>): ArchivedRefCandidate[] {
  const out: ArchivedRefCandidate[] = []
  const seen = new Set<string>()
  const push = (rawId: string, sourceTool?: string) => {
    const refId = rawId.trim()
    if (!VALID_REF_ID_RE.test(refId) || seen.has(refId)) return
    seen.add(refId)
    out.push({ refId, sourceTool: sourceTool || undefined })
  }

  for (const t of tools) {
    if (typeof t.ref_id === 'string') {
      push(t.ref_id, t.name)
    }
    if (t.input && typeof t.input === 'object' && !Array.isArray(t.input)) {
      const rec = t.input as Record<string, unknown>
      if (typeof rec.ref_id === 'string') {
        push(rec.ref_id, t.name)
      }
    }
    if (typeof t.preview === 'string' && t.preview.includes('ref_id=')) {
      REF_ID_MARKER_RE.lastIndex = 0
      let m: RegExpExecArray | null
      while ((m = REF_ID_MARKER_RE.exec(t.preview)) !== null) {
        if (m[1]) push(m[1], t.name)
      }
    }
  }
  return out
}
