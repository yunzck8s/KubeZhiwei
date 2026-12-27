// 知微台（AI 智能诊断 Agent）API。统一响应信封 { msg, data }，端点均在 /api/agent/ 下。
// 后端未启用 agent 时接口返回 503 + msg，页面按普通错误展示即可。
import { rawGet, rawGetWithHeaders, rawSend } from './client'
import type { TroubleshootingExperience } from './aiExperiences'
import type { MemoryPolicy, MemoryRecalledEventPayload, MemorySavedEventPayload, TurnMemoryRecord } from './aiMemory'
export * from './aiExperiences'
import type { ProviderShareSummary } from './aiSharing'
export * from './aiSharing'
import type {
  AgentApiProtocol,
  AgentHarnessEngine,
  ChatCostEventFields,
  CommitSecretChangeRequest,
  PrepareSecretChangeRequest,
} from './aiHarness'
export * from './aiHarness'
import { authHeaders, redirectOnUnauthorized, withAuthTicket } from './auth'
import type { AgentRemediationSettings, RemediationMode } from '../lib/remediation'

export type { AgentRemediationSettings, RemediationMode }

// ===== 类型（与后端契约一致） =====
export type Effort = 'low' | 'medium' | 'high' | 'max'

// Claude Agent SDK 原生权限模式，直传 sidecar 的 options.permissionMode（平台不做策略判定）。
// 含义见 sdk.d.ts PermissionMode；UI 文案在 lib/permissionModes.ts
export type PermissionMode = 'default' | 'acceptEdits' | 'bypassPermissions' | 'plan' | 'dontAsk' | 'auto'

/** agent TodoWrite 任务清单项（todo_update 事件为完整快照，整体替换） */
export interface TodoItem {
  content: string
  status: 'pending' | 'in_progress' | 'completed'
  activeForm?: string
}

export interface AiModel {
  id: string
  label: string
  context_window: number
  effort_levels: Effort[]
  note?: string
  default_disabled?: boolean
}

export type QuotaMode = 'cost' | 'weighted_tokens' | 'turns' | 'unlimited'
export type QuotaPeriod = 'total' | 'daily' | 'weekly' | 'monthly' | 'rolling_5h'
export type QuotaCurrency = 'CNY' | 'USD'
export type ProviderOwnership = 'mine' | 'shared' | 'platform'
export type ProviderOwnerScope = 'personal' | 'platform'
export type ProviderShareMode = 'private' | 'all_users' | 'specific_users'

export interface ModelPricingOverride {
  input_per_1m?: number; cache_write_per_1m?: number; cache_read_per_1m?: number; output_per_1m?: number; currency?: QuotaCurrency
}

export interface UserQuotaStatus {
  allowed: boolean; pool_allowed?: boolean; user_allowed?: boolean; reason?: string; quota_mode: QuotaMode; currency?: QuotaCurrency
  limit: number; used: number; reserved?: number; remaining: number; percent_used?: number; period: QuotaPeriod
  output_weight?: number; reset_at?: string; unlimited?: boolean; pool_exhausted?: boolean; pool_quota_mode?: QuotaMode | string; pool_limit?: number; pool_used?: number
}

export interface AiProvider {
  id: string
  name: string
  template: string
  logo?: string
  base_url: string
  auth_style: string
  api_protocol?: AgentApiProtocol
  /** 已掩码（如 sk-****wxyz）；非所有者可见条目在后端置空 */
  api_key: string
  models: AiModel[]
  enabled: boolean
  created_at: string
  updated_at: string
  owner_user_id?: string
  owner_scope?: ProviderOwnerScope | string
  owner_name?: string
  ownership?: ProviderOwnership | string
  share_mode?: ProviderShareMode | string
  shared_models?: string[]
  model_pricing?: Record<string, ModelPricingOverride>
  my_quota?: UserQuotaStatus | null
  share_summary?: ProviderShareSummary | null
}

export interface AiTemplate {
  template: string
  vendor?: string
  vendor_name?: string
  vendor_summary?: string
  plan_name?: string
  default_logo?: string
  editable_base_url?: boolean
  can_fetch_models?: boolean
  name: string
  base_url: string
  auth_style: string
  api_protocol?: AgentApiProtocol
  models: AiModel[]
  /** 模板说明（含频控提示） */
  doc: string
}

export interface ModelRef {
  provider_id: string
  model_id: string
  effort: Effort
}

export interface AgentSettings {
  chat_default?: ModelRef
  investigate: ModelRef
  investigate_fallbacks: ModelRef[]
  /** 自动告警分析开关：开启后新 firing 告警自动后台分诊并推送企微 */
  investigate_enabled: boolean
  /** 告警受控自愈设置（off / approval / auto + 安全护栏） */
  remediation?: AgentRemediationSettings
}

export interface ContextUsageCategory {
  name: string
  tokens: number
}

export interface ContextUsageInfo extends ChatUsage {
  total_context_tokens?: number
  context_window?: number
  auto_compact_threshold?: number
  percentage?: number
  source?: 'todo_write' | 'legacy_task' | string
  categories?: ContextUsageCategory[]
}

export interface AiSession {
  id: string
  sdk_session_id: string
  title: string
  /** 标题来源：rule=规则提炼，ai=大模型智能总结，manual=用户手动重命名，空=待智能总结 */
  title_source?: string
  /** 会话类型："investigate" = 告警分诊会话（自动后台创建）；"schedule" = 定时巡检后台会话；人工对话会话无此字段 */
  kind?: string; _placeholder?: boolean
  source_cluster?: string; source_namespace?: string; context?: { cluster?: string; namespace?: string }
  provider_id: string
  provider_name: string
  model_id: string
  effort: string
  subagent_provider_id?: string
  subagent_provider_name?: string
  subagent_enabled?: boolean | null
  subagent_model_id?: string
  subagent_effort?: string
  provider_owner_id?: string
  model_label?: string
  forked_from_session_id?: string
  created_at: string
  updated_at: string
  updated_at_sort_key?: string
  total_input_tokens: number
  total_output_tokens: number
  total_cost_usd: number
  last_context_tokens?: number
  last_context_window?: number
  last_context_usage?: ContextUsageInfo | null
}

// 告警分诊会话：kind="investigate"；标题前缀兜底 kind 字段上线前已存在的存量分诊会话
export const isInvestigateSession = (s: AiSession) =>
  s.kind === 'investigate' || s.title.startsWith('告警分诊：')

// 只用于从普通列表隐藏已退役的巡检历史会话；不再提供巡检筛选或报告入口
export const isLegacyInspectionSession = (s: AiSession) =>
  s.kind === 'inspection' || s.title.startsWith('智能巡检解读：')

// 定时巡检后台会话：kind="schedule"
export const isScheduleSession = (s: AiSession) => s.kind === 'schedule'

export interface AiSessionMessage {
  turn_id?: string
  stop_reason?: 'stop' | 'error' | 'aborted' | 'length' | 'toolUse'
  role: 'user' | 'assistant'
  text: string
  thinking?: string
  tools: { id?: string; name: string; input: unknown; parent_id?: string | null }[]
  /** 工具结果：挂在紧随 assistant 的 user 消息上，前端按 tool_use_id 跨消息关联回填 */
  results?: { tool_use_id?: string; is_error?: boolean; preview?: string; truncated?: boolean; full_len?: number }[]
  usage?: ChatUsage
  context_usage?: ContextUsageInfo | null
}

export interface SubagentTaskUsage {
  total_tokens: number
  tool_uses: number
  duration_ms: number
}

export interface SubagentSsePayload {
  task_id: string
  tool_use_id: string | null
  subagent_type: string | null
  description: string
  last_tool_name: string | null
  summary: string | null
  usage: SubagentTaskUsage | null
  model_label: string | null
  status: 'running' | 'completed' | 'failed' | 'stopped'
}

export interface ChatRequest {
  session_id?: string
  message: string
  provider_id?: string
  model_id?: string
  effort?: Effort
  subagent_enabled?: boolean
  subagent_follow_main?: boolean
  subagent_provider_id?: string
  subagent_model_id?: string
  subagent_effort?: Effort
  continue_from_max_turns?: boolean
  continue_turns?: boolean
  allow_model_switch?: boolean
  permission_mode?: PermissionMode
  context?: { cluster?: string; namespace?: string; alert?: unknown }
  /** 本轮附件清单（文件已先经 uploadAgentFile 落到会话工作目录，这里只带路径） */
  attachments?: { path: string; size?: number; mime?: string }[]; memory_disabled?: boolean
}

// ===== Provider 管理 =====
export const listAiProviders = (params?: { include_platform?: boolean; scope?: string; view?: 'chat' | 'manage' }) =>
  rawGet<{ providers: AiProvider[]; templates: AiTemplate[] }>(
    '/api/agent/providers',
    params
      ? {
          include_platform:
            params.include_platform !== undefined ? String(params.include_platform) : undefined,
          scope: params.scope,
          view: params.view,
        }
      : undefined,
  )

export interface ProviderPayload {
  template: string
  name?: string
  logo?: string
  api_key: string
  models?: AiModel[]
  base_url?: string
  auth_style?: string
  api_protocol?: AgentApiProtocol
  owner_scope?: ProviderOwnerScope
  share_mode?: ProviderShareMode
  shared_models?: string[]
  model_pricing?: Record<string, ModelPricingOverride>
}

export const createAiProvider = (body: ProviderPayload) =>
  rawSend<unknown>('POST', '/api/agent/providers', body)

// 完整 provider；api_key 传空字符串 = 保持不变
export const updateAiProvider = (id: string, body: Partial<AiProvider> & { api_key: string }) =>
  rawSend<unknown>('PUT', '/api/agent/providers', body, { id })

export const deleteAiProvider = (id: string) =>
  rawSend<unknown>('DELETE', '/api/agent/providers', undefined, { id })

// 一键获取模型列表：body 为 provider 表单当前值，无需先保存；返回丰富化后的模型清单
export const fetchAiProviderModels = (body: {
  id?: string
  template: string
  base_url: string
  auth_style: string
  api_protocol?: AgentApiProtocol
  api_key: string
  owner_scope?: ProviderOwnerScope | string
}) => rawSend<{ models: AiModel[] }>('POST', '/api/agent/providers/fetch-models', body)

// ===== 供应商共享配置、配额池与用量分析（由 ./aiSharing 统一实现与导出） =====

// ===== 用户个人 AI 偏好（粘性模型与子代理配置）=====
export interface UserAiPreferences {
  user_id?: string; last_provider_id: string; last_model_id: string; last_effort: Effort
  subagent_enabled: boolean; subagent_provider_id: string; subagent_model_id: string; subagent_effort: Effort; updated_at?: string
}
export const getUserAiPreferences = () => rawGet<UserAiPreferences>('/api/agent/preferences')
export const putUserAiPreferences = (body: Partial<UserAiPreferences>) => rawSend<UserAiPreferences>('PUT', '/api/agent/preferences', body)

// ===== 场景设置 =====
export const getAiSettings = () => rawGet<AgentSettings>('/api/agent/settings')

export const putAiSettings = (body: AgentSettings) =>
  rawSend<unknown>('PUT', '/api/agent/settings', body)

// ===== Sidecar 运行参数 =====
// 稀疏对象：缺省键 = 跟随 sidecar 默认值；PUT 只携带要设置的键，省略的键被重置为默认
export interface SidecarSettings {
  max_concurrent_sessions?: number
  agent_max_turns?: number
  session_idle_ttl_ms?: number
  stream_stall_ms?: number
  k8s_mcp_enabled?: boolean
  k8s_mcp_access?: 'readonly' | 'no-destructive' | 'full'
  builtin_tools_access?: 'full' | 'off'
  // ===== Claude Agent SDK 原生选项 =====
  /** Options.thinking.type：adaptive 由模型决定 / enabled 固定预算 / disabled 关闭 */
  thinking_type?: 'adaptive' | 'enabled' | 'disabled'
  /** Options.thinking.display：summarized 才会回传思考内容（前端思考区靠它） */
  thinking_display?: 'summarized' | 'omitted'
  /** Options.thinking.budgetTokens，仅 thinking_type=enabled 有意义 */
  thinking_budget_tokens?: number
  /** Options.fallbackModel：主模型不可用时的回退模型 id */
  fallback_model?: string
  /** CLAUDE_CODE_MAX_RETRIES */
  max_retries?: number
  /** Pi 工具按需检索。未设置时默认开启，显式 false 关闭。 */
  enable_tool_search?: boolean
  /** 工具确认等待超时（毫秒），超时按拒绝 */
  confirm_timeout_ms?: number
  /** skill 安装命令硬超时（毫秒） */
  install_timeout_ms?: number
  /** 自动记忆总开关（写 CLI settings.json，非请求体下发） */
  auto_memory_enabled?: boolean
  /** 后台记忆固化（同上）；会额外发起模型调用 */
  auto_dream_enabled?: boolean
  /** 新建会话默认执行引擎（存量会话按原绑定路由） */
  harness_engine?: AgentHarnessEngine
  /** 紧急禁用 Pi 引擎（Pi 历史会话保持只读） */
  pi_disabled?: boolean
  /** 并发控制版本与显式解除熔断动作（PUT 时透传 expected_version / clear_pi_disabled） */
  settings_version?: number; expected_version?: number; clear_pi_disabled?: boolean
  /** host_exec Tier 0 只读命令审批策略 */
  host_exec_tier0_policy?: 'auto_approve' | 'session_once' | 'always_ask'
  /** 是否要求非超管用户使用非 root 只读凭据执行 host_exec */
  host_exec_require_non_root_for_normal_users?: boolean
}

export const getSidecarSettings = () => rawGet<SidecarSettings>('/api/agent/sidecar-settings')

export const updateSidecarSettings = (body: SidecarSettings) =>
  rawSend<unknown>('PUT', '/api/agent/sidecar-settings', body)

// ===== 会话 =====
export interface AiSessionPage {
  items: AiSession[]
  hasMore: boolean
  nextBefore?: string
  nextBeforeId?: string
}

export const listAiSessions = () => rawGet<AiSession[]>('/api/agent/sessions')

export async function listAiSessionsPage(params?: {
  limit?: number
  before?: string
  before_id?: string
}): Promise<AiSessionPage> {
  const { data, headers } = await rawGetWithHeaders<AiSession[]>('/api/agent/sessions', params)
  const items = Array.isArray(data) ? data : []
  const hasMore = (headers.get('X-Has-More') ?? '').trim().toLowerCase() === 'true'
  const last = items.length > 0 ? items[items.length - 1] : undefined
  const headerBefore = headers.get('X-Next-Before')?.trim() || undefined
  const headerBeforeId = headers.get('X-Next-Before-Id')?.trim() || undefined
  return {
    items,
    hasMore,
    nextBefore: headerBefore ?? (hasMore ? last?.updated_at_sort_key || last?.updated_at || undefined : undefined),
    nextBeforeId: headerBeforeId ?? (hasMore ? last?.id || undefined : undefined),
  }
}

/**
 * 预建空会话。只在「首轮就带附件」时需要——附件上传按 session 定位工作目录，
 * 而常规路径下会话是后端在首轮 chat 里现建的，此时前端还没有 id。
 * 标题留空，由首轮消息补写。
 */
export const createAiSession = () => rawSend<AiSession>('POST', '/api/agent/sessions')

export interface PromptSuggestionPayload { session_id: string; turn_id: string; suggestion: string }

export const getAiSessionDetail = (id: string) =>
  rawGet<Partial<MemoryPolicy> & { session: AiSession; messages: AiSessionMessage[]; turn_costs_unavailable?: boolean; turn_costs?: (ChatCostEventFields & { turn_id: string; total_cost_usd: number })[]; history_error?: string; messages_truncated?: boolean; truncated?: boolean; turn_memory_recalls?: Record<string, TurnMemoryRecord>; prompt_suggestion?: PromptSuggestionPayload }>('/api/agent/session/detail', { id })

export const deleteAiSession = (id: string) =>
  rawSend<unknown>('DELETE', '/api/agent/sessions', undefined, { id })

export const renameAiSession = (id: string, title: string) =>
  rawSend<AiSession>('PUT', '/api/agent/sessions/title', { id, title })

export const summarizeAiSessionTitles = () =>
  rawSend<{ queued: number }>('POST', '/api/agent/sessions/summarize')

export const forkAiSession = (id: string) =>
  rawSend<AiSession>('POST', `/api/agent/sessions/${encodeURIComponent(id)}/fork`)

// ===== 工具确认回执 & K8s 变更预检 / Secret 带外（OOB）安全写入 =====
// agent 工具调用挂起等待确认时，前端把用户决定 POST 回去；卡片状态以 SSE tool_confirm_resolved 事件为准。
export const confirmTool = (body: {
  session_id: string
  turn_id?: string
  tool_use_id: string
  decision: 'allow' | 'allow_always' | 'deny'
  answers?: Record<string, string>
  reason?: string
}) => rawSend<unknown>('POST', '/api/agent/chat/confirm', body)

export interface K8sManagedByInfo {
  tool: string
  release: string
  warning: string
}

export interface K8sToolPreviewRequest {
  session_id?: string
  tool_name: string
  tool_input: unknown
  cluster?: string
}

export interface K8sToolPreviewResponse {
  supported: boolean
  risk_level: 'low' | 'medium' | 'high'
  risk_reasons: string[]
  warnings: string[]
  blocked: boolean
  block_reason: string
  system_namespace: boolean
  single_approval_only: boolean
  cluster: string
  namespace: string
  kind: string
  name: string
  summary: string
  managed_by?: K8sManagedByInfo
  dry_run_ok: boolean
  dry_run_error: string
  diff: string
  host_target?: { host_id?: string; host_name?: string; ip?: string; ssh_user?: string; sensitivity?: string; cluster_name?: string }
  shell_inspection?: Record<string, unknown>
}

export const previewK8sTool = (body: K8sToolPreviewRequest) =>
  rawSend<K8sToolPreviewResponse>('POST', '/api/agent/k8s/preview', body)

export interface PrepareSecretChangeResponse {
  ticket_id: string
  expires_in_seconds: number
  cluster: string
  namespace: string
  name: string
  exists: boolean
  immutable: boolean
  secret_type: string
  existing_keys: string[]
  requested_keys: string[]
  format_hint: string
  system_namespace: boolean
  risk_level: 'low' | 'medium' | 'high'
  risk_reasons: string[]
  managed_by?: K8sManagedByInfo
}

export const prepareSecretChange = (body: PrepareSecretChangeRequest) =>
  rawSend<PrepareSecretChangeResponse>('POST', '/api/agent/k8s/secret-changes/prepare', body)

export interface CommitSecretChangeResponse {
  ticket_id: string
  committed: boolean
  cluster: string
  namespace: string
  name: string
  keys_updated: string[]
  keys_deleted: string[]
  sha256_prefix: string
  managed_by?: K8sManagedByInfo
}

export const commitSecretChange = (ticketId: string, body: CommitSecretChangeRequest) =>
  rawSend<CommitSecretChangeResponse>(
    'POST',
    `/api/agent/k8s/secret-changes/${encodeURIComponent(ticketId)}/commit`,
    body,
  )

// ===== Skill 管理（SDK 原生 skill）=====
// 文件落在 CLI 自动发现的 user 级目录；启用名单经 options.skills 下发，停用即对模型不可见。
export interface AgentSkillInfo {
  name: string
  description: string
  /** 随镜像发布：只读、可停用不可删（告警分诊依赖内置手册） */
  builtin: boolean
  enabled: boolean
  files: string[]
}

export const listAgentSkills = () =>
  rawGet<{ skills: AgentSkillInfo[]; dir: string }>('/api/agent/skills')

export const readAgentSkillFile = (name: string, path = 'SKILL.md') =>
  rawGet<{ content: string }>('/api/agent/skills/file', { name, path })

export const writeAgentSkillFile = (name: string, path: string, content: string) =>
  rawSend<unknown>('PUT', '/api/agent/skills/file', { name, path, content })

export const setAgentSkillEnabled = (name: string, enabled: boolean) =>
  rawSend<unknown>('PUT', '/api/agent/skills/enabled', { name, enabled })

export const deleteAgentSkill = (name: string) =>
  rawSend<unknown>('DELETE', '/api/agent/skills', undefined, { name })

async function throwResponseError(resp: Response): Promise<never> {
  redirectOnUnauthorized(resp.status)
  let message = `请求失败 (${resp.status})`
  try {
    const j = await resp.json()
    if (j && typeof j.msg === 'string' && j.msg) message = j.msg
  } catch { /* 非 JSON 响应 */ }
  throw new Error(message)
}

/** 上传 skill：.zip 自动解包，其余按单文件存入。上限 16 MiB */
export async function uploadAgentSkill(name: string, file: File) {
  const fd = new FormData()
  fd.append('file', file)
  fd.append('name', name)
  const resp = await fetch('/api/agent/skills/upload', { method: 'POST', headers: { ...authHeaders() }, body: fd })
  if (!resp.ok) await throwResponseError(resp)
}

/**
 * 执行安装命令（npx / git clone 等），输出逐行回显。
 * 返回 abort 函数；命令在 sidecar 容器的 skill 目录下执行。
 */
export function installAgentSkill(
  command: string,
  handlers: { onLine: (text: string) => void; onDone: (code: number, error?: string) => void },
): () => void {
  const ctrl = new AbortController()
  void (async () => {
    try {
      const resp = await fetch('/api/agent/skills/install', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...authHeaders() },
        body: JSON.stringify({ command }),
        signal: ctrl.signal,
      })
      if (!resp.ok || !resp.body) {
        redirectOnUnauthorized(resp.status)
        handlers.onDone(-1, `请求失败 (${resp.status})`)
        return
      }
      const reader = resp.body.getReader()
      const decoder = new TextDecoder()
      let buf = ''
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        buf += decoder.decode(value, { stream: true })
        // SSE 帧以空行分隔
        let sep: number
        while ((sep = buf.indexOf('\n\n')) >= 0) {
          const frame = buf.slice(0, sep)
          buf = buf.slice(sep + 2)
          let ev = ''
          let data = ''
          for (const line of frame.split('\n')) {
            if (line.startsWith('event: ')) ev = line.slice(7)
            else if (line.startsWith('data: ')) data = line.slice(6)
          }
          if (!ev) continue
          try {
            const d = JSON.parse(data) as { text?: string; code?: number; error?: string }
            if (ev === 'line' && d.text !== undefined) handlers.onLine(d.text)
            else if (ev === 'done') handlers.onDone(d.code ?? -1, d.error)
          } catch {
            /* 非 JSON data：忽略该帧，不中断整条流 */
          }
        }
      }
    } catch (e) {
      if ((e as Error).name !== 'AbortError') handlers.onDone(-1, (e as Error).message)
    }
  })()
  return () => ctrl.abort()
}

// ===== Memory 管理 =====
export * from './aiMemory'

// ===== 会话工作区文件 =====
// agent 会话的工作区文件浏览，按 session + 相对路径寻址；除 download 外均为 { msg, data } 信封。
export interface AgentFileEntry {
  name: string
  /** true = 目录 */
  dir: boolean
  size: number
  /** RFC3339 字符串或 unix 时间戳，前端防御性解析 */
  mtime: string | number
}

export const listAgentFiles = (session: string, path: string) =>
  rawGet<{ path: string; entries: AgentFileEntry[] }>('/api/agent/files/list', { session, path })

const IGNORED_WORKSPACE_DIRS = new Set(['uploads', 'node_modules', '.git'])

/** 递归枚举会话工作区内所有非隐藏产出文件（跳过 uploads 等内部目录，name 为相对工作区根路径） */
export async function listAgentWorkspaceFilesFlat(session: string, maxDepth = 3): Promise<AgentFileEntry[]> {
  const out: AgentFileEntry[] = []
  async function walk(relDir: string, depth: number): Promise<void> {
    if (depth > maxDepth || out.length >= 120) return
    const res = await listAgentFiles(session, relDir).catch(() => null)
    const entries = res?.entries ?? []
    const subdirs: string[] = []
    for (const e of entries) {
      if (!e.name || e.name.startsWith('.')) continue
      const relPath = relDir ? `${relDir}/${e.name}` : e.name
      if (e.dir) {
        if (!IGNORED_WORKSPACE_DIRS.has(e.name)) subdirs.push(relPath)
      } else {
        out.push({ ...e, name: relPath })
      }
    }
    if (depth < maxDepth && subdirs.length > 0) {
      await Promise.all(subdirs.map((d) => walk(d, depth + 1)))
    }
  }
  await walk('', 0)
  return out
}

export const readAgentFile = (session: string, path: string) =>
  rawGet<{ name: string; size: number; text: string; truncated: boolean; binary?: boolean }>(
    '/api/agent/files/read',
    { session, path },
  )

export const renameAgentFile = (session: string, path: string, newName: string) =>
  rawSend<unknown>('POST', '/api/agent/files/rename', { session, path, new_name: newName })

export const mkdirAgentFile = (session: string, path: string) =>
  rawSend<unknown>('POST', '/api/agent/files/mkdir', { session, path })

export const deleteAgentFile = (session: string, path: string) =>
  rawSend<unknown>('DELETE', '/api/agent/files', undefined, { session, path })

// 新建/覆盖文本文件（父目录需已存在，content ≤ 1MiB）
export const writeAgentFile = (session: string, path: string, content: string) =>
  rawSend<unknown>('POST', '/api/agent/files/write', { session, path, content })

// 上传走 multipart 表单（不经 rawSend 的 JSON 头；Content-Type 由浏览器带 boundary 自动生成），≤ 32MiB
export async function uploadAgentFile(session: string, path: string, file: File) {
  const fd = new FormData()
  fd.append('file', file)
  fd.append('session', session)
  fd.append('path', path)
  const resp = await fetch('/api/agent/files/upload', { method: 'POST', headers: { ...authHeaders() }, body: fd })
  if (!resp.ok) await throwResponseError(resp)
}

// 下载/图片预览走原始字节流（非 JSON 信封）：fetch 带 Bearer，返回 Blob 由调用方转 objectURL / a.download
export async function fetchAgentFileBlob(session: string, path: string): Promise<Blob> {
  const q = new URLSearchParams({ session, path })
  const resp = await fetch(`/api/agent/files/download?${q.toString()}`, { headers: { ...authHeaders() } })
  if (!resp.ok) await throwResponseError(resp)
  return resp.blob()
}

// 目录由后端打包为 <name>.tar.gz
export async function downloadAgentFile(session: string, path: string, name: string, dir: boolean) {
  const blob = await fetchAgentFileBlob(session, path)
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = dir ? `${name}.tar.gz` : name
  a.click()
  URL.revokeObjectURL(url)
}

// artifact 面板 HTML 预览的 iframe 直出地址：inline 原始字节、按扩展名给 Content-Type、no-store。
// iframe 无法带 Bearer 头，异步换取 30s 单次 ?ticket=。
export const agentFileRawUrl = (session: string, path: string): Promise<string> =>
  withAuthTicket(`/api/agent/files/raw?session=${encodeURIComponent(session)}&path=${encodeURIComponent(path)}`)

// ===== 工具调用审计 =====
// decision 为空 = 工具执行记录（PostToolUse）；非空 = 确认决策记录（allow/allow_always/deny/timeout）
export interface AuditEntry {
  ts: string; user_id?: string; actor?: string; actor_type?: string; via_agent?: boolean
  session_id: string; sdk_session_id?: string; turn_id?: string; tool_use_id?: string
  source_ip?: string; cluster?: string; target_kind?: string; target_namespace?: string; target_name?: string
  tool_name: string; tool_input?: unknown; duration_ms?: number; decision?: string; reason?: string
}

// decision 过滤：allow/allow_always/deny/timeout 精确匹配；confirm=全部确认决策；exec=全部执行记录
export const fetchAuditLogs = (params: {
  actor?: string; source?: string; session_id?: string; tool_name?: string; decision?: string; page?: number; page_size?: number
}) => rawGet<{ total: number; items: AuditEntry[] }>('/api/agent/audit', params)

// ===== 对话（SSE 流） =====
// POST 无法用 EventSource，改用 fetch + ReadableStream 按 SSE 协议解析。

/** done 事件的 token 统计（SDK usage 原样透传，只声明用得到的字段） */
export interface ChatUsage {
  input_tokens?: number
  output_tokens?: number
  cache_read_input_tokens?: number
  cache_creation_input_tokens?: number
}

/** SSE 事件载荷：覆盖 resolved / init / message_delta / tool_call / done / error 全部字段（可选）。 */
export interface ChatEventData extends ChatCostEventFields {
  // resolved / init
  session_id?: string
  memory_disabled?: boolean
  policy_revision?: number
  memory_warning?: string
  sdk_session_id?: string
  provider_id?: string
  provider_name?: string
  model?: string
  effort?: string
  subagent_enabled?: boolean
  subagent_model_id?: string
  subagent_effort?: string
  /** effort 被能力表降级时的说明 */
  effort_note?: string
  // title_updated（异步智能总结完成后实时推送）
  title?: string
  // message_delta
  text?: string
  /** 子代理嵌套标记：非 null = 该事件发生在子代理内部（message_delta / tool_call_start / tool_call_result 可携带） */
  parent_id?: string | null
  // tool_call_start
  id?: string
  name?: string
  input?: unknown
  /** 工具名为 Task/Agent 时携带：子代理类型与任务描述 */
  subagent_type?: string
  description?: string
  // tool_call_result
  tool_use_id?: string
  is_error?: boolean
  preview?: string
  /** preview 是否被截断（上限见 sidecar TOOL_PREVIEW_MAX），及原始结果长度 */
  truncated?: boolean
  full_len?: number
  // tool_confirm_request（复用上方 tool_use_id / name / input）/ tool_confirm_resolved
  decision?: string
  timeout_ms?: number
  answers?: Record<string, string>
  single_approval_only?: boolean; risk_warning?: string; shell_inspection?: Record<string, unknown>
  grayzone_reason?: string; approval_mode?: string; risk_tier?: string
  // tool_permission_denied：SDK 在 auto/dontAsk 模式下自行拒绝，不经 canUseTool
  tool_name?: string
  reason?: string
  // tool_input_delta（写文件类工具 Write/Edit/MultiEdit/NotebookEdit 流式 JSON 增量）
  file_path?: string
  content?: string
  old_string?: string
  new_string?: string
  // todo_update
  todos?: TodoItem[]
  // queue_update（运行中插话纠偏与排队追问队列快照）
  steering?: string[]
  follow_up?: string[]
  /** 仅模型实际接收队列中的用户消息时携带。 */
  consumed?: string
  // context_usage 事件载荷（主线程单次请求 / compact_boundary / sdk_context_usage）
  input_tokens?: number
  output_tokens?: number
  cache_read_input_tokens?: number
  cache_creation_input_tokens?: number
  total_context_tokens?: number
  context_window?: number
  auto_compact_threshold?: number
  percentage?: number
  source?: 'todo_write' | 'legacy_task' | string
  categories?: ContextUsageCategory[]
  // done
  /** 本轮全部 API 请求累加（缓存命中随请求数重复计入，只能用于计费口径） */
  usage?: (ChatUsage & Partial<SubagentTaskUsage>) | null
  /** 主线程最后一次 API 请求的 usage：反映当前上下文占用 */
  context_usage?: ContextUsageInfo | null
  total_cost_usd?: number
  num_turns?: number
  duration_ms?: number
  duration_api_ms?: number
  ttft_ms?: number
  decode_duration_ms?: number
  tokens_per_sec?: number
  model_usage?: Record<string, unknown>
  // error
  code?: string
  message?: string
  http_status?: number
  // turn_start（回合起点合成事件，seq 0）：重接时据此重建用户气泡与 assistant 气泡
  started_at?: string
  // buffer_overflow：回放缓冲超限，重放不完整（复用 reason）
  // subagent_start / subagent_progress / subagent_done (canonical SubagentSsePayload + legacy aliases)
  task_id?: string; last_tool_name?: string | null; model_label?: string | null
  status?: 'running' | 'completed' | 'failed' | 'stopped'
  subagent_id?: string; subagent_name?: string; subagent_status?: 'running' | 'done' | 'error' | 'fallback'; subagent_model?: string
  subagent_provider_id?: string; subagent_provider?: string; from_model?: string; to_model?: string; step?: number; summary?: string | null; elapsed_ms?: number
  // step_usage（单步实时用量与费用累加）
  turn_id?: string; role_kind?: 'main' | 'subagent' | 'investigate' | 'schedule' | string; ledger_id?: string; recorded?: boolean
  weighted_tokens?: number; cost_amount?: number; cost_currency?: QuotaCurrency | string; step_count?: number
  // max_turns_paused & quota_exhausted & experience_proposed
  max_turns?: number; current_turns?: number; can_resume?: boolean
  quota_mode?: QuotaMode; currency?: QuotaCurrency; quota_limit?: number; quota_used?: number; quota_scope?: 'user' | 'pool' | string; reset_at?: string
  experience?: TroubleshootingExperience; experience_id?: string; memory_recalled?: MemoryRecalledEventPayload; memory_saved?: MemorySavedEventPayload
}

export interface StreamHandlers {
  /** ts = 事件真实发生时刻（epoch 毫秒，来自 SSE 的 id 行）。重放的历史事件带的是**原始**时刻，
   *  不是收到它的时刻——「已耗时」计时器靠它才能在切页面/刷新后仍然准 */
  onEvent: (event: string, data: ChatEventData, ts?: number) => void
  /** 流自然结束（done 后的 EOF）或异常中断（连接被掐）时回调；abort 不触发（调用方已自行收尾） */
  onEnd?: () => void
}

/**
 * SSE 流读取内核：起请求、按空行分帧、逐帧回调，返回退订函数。
 * streamChat（起新回合，POST）与 attachChat（重接已有回合，GET）共用。
 *
 * 重要语义变更：退订**不等于**停止。回合跑在 Go 侧的 turn broker 里，断开只是不再跟随；
 * 真要停必须调 stopChat()。
 */
function readSse(url: string, init: RequestInit, handlers: StreamHandlers): () => void {
  const ctrl = new AbortController()
  const emitError = (code: string, message: string, httpStatus?: number) =>
    handlers.onEvent('error', httpStatus !== undefined ? { code, message, http_status: httpStatus } : { code, message })

  const parseFrame = (frame: string) => {
    let event = 'message'
    let ts: number | undefined
    const dataLines: string[] = []
    for (const line of frame.split('\n')) {
      if (line.startsWith('event:')) event = line.slice(6).trim()
      else if (line.startsWith('data:')) dataLines.push(line.slice(5).replace(/^ /, ''))
      else if (line.startsWith('id:')) {
        const n = Number(line.slice(3).trim())
        if (Number.isFinite(n) && n > 0) ts = n
      }
    }
    if (dataLines.length === 0) return
    let data: ChatEventData = {}
    try {
      data = JSON.parse(dataLines.join('\n')) as ChatEventData
    } catch {
      /* 忽略坏帧 */
    }
    handlers.onEvent(event, data, ts)
  }

  ;(async () => {
    try {
      const resp = await fetch(url, { ...init, signal: ctrl.signal })
      // A gateway error or empty success cannot establish the outcome of a turn.
      if (resp.status >= 500 || (resp.ok && !resp.body)) {
        emitError('network', `连接中断 (${resp.status})`, resp.status)
        handlers.onEnd?.()
        return
      }
      if (!resp.ok || !resp.body) {
        redirectOnUnauthorized(resp.status)
        let message = `请求失败 (${resp.status})`
        try {
          const j = await resp.json()
          if (j && typeof j.msg === 'string' && j.msg) message = j.msg
        } catch {
          /* 非 JSON 响应 */
        }
        emitError(resp.status === 404 ? 'no_live_turn' : 'http', message, resp.status)
        return
      }
      const reader = resp.body.getReader()
      const decoder = new TextDecoder()
      let buf = ''
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        buf += decoder.decode(value, { stream: true })
        // 按空行分帧（兼容 \r\n）
        for (;;) {
          const idx = buf.search(/\r?\n\r?\n/)
          if (idx < 0) break
          const frame = buf.slice(0, idx)
          const m = buf.slice(idx).match(/^\r?\n\r?\n/)
          buf = buf.slice(idx + (m ? m[0].length : 2))
          parseFrame(frame)
        }
      }
      // 流自然结束（done 事件后的 EOF；若 done 未到达即为异常中断）——通知调用方兜底收尾
      handlers.onEnd?.()
    } catch (e) {
      if (ctrl.signal.aborted) return
      emitError('network', (e as Error).message || '网络错误，连接中断')
      handlers.onEnd?.()
    }
  })()

  return () => ctrl.abort()
}

/** 起一轮新对话并跟随其事件流。返回退订函数（退订不停止回合，停止走 stopChat） */
export function streamChat(body: ChatRequest, handlers: StreamHandlers): () => void {
  return readSse(
    '/api/agent/chat',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream', ...authHeaders() },
      body: JSON.stringify(body),
    },
    handlers,
  )
}

/**
 * 重接一个仍在后台跑的回合（切页面回来 / F5 / 换标签页）。
 * 服务端从回合起点全量重放（含 turn_start），随后转实时；无活动回合时首个事件为
 * error/no_live_turn，调用方据此回落到冷加载会话历史。
 */
export function attachChat(sessionId: string, handlers: StreamHandlers): () => void {
  return readSse(
    `/api/agent/chat/attach?session_id=${encodeURIComponent(sessionId)}`,
    { method: 'GET', headers: { Accept: 'text/event-stream', ...authHeaders() } },
    handlers,
  )
}

/** 正在后台运行的回合。用于顶部待确认徽标、进页认领、历史抽屉运行中标记 */
export interface RunningTurn {
  session_id: string; turn_id?: string
  title: string
  started_at: string
  pending_confirms: number
}

export interface AgentRunSummary {
  session_id: string; turn_id?: string; title: string; status?: 'running' | 'waiting_confirm' | 'paused' | 'done' | 'error'
  started_at: string; updated_at?: string; pending_confirms: number; subagent_count?: number
  kind?: string; provider_id?: string; model_id?: string; owner_user_id?: string
}

export interface AgentEventsHandlers {
  onEvent: (event: string, data: ChatEventData & { runs?: AgentRunSummary[]; run?: AgentRunSummary; quota_alert?: unknown; prompt_suggestion?: PromptSuggestionPayload }, ts?: number) => void
  onEnd?: () => void
}

/** 订阅当前用户可见的全局知微台运行事件流（GET /api/agent/events SSE） */
export function subscribeAgentEvents(handlers: AgentEventsHandlers): () => void {
  return readSse('/api/agent/events', { method: 'GET', headers: { Accept: 'text/event-stream', ...authHeaders() } }, handlers as StreamHandlers)
}

export const listRunningTurns = () => rawGet<RunningTurn[]>('/api/agent/chat/running')

/** 停止一轮后台回合（唯一的停止入口——断开 SSE 只是退订） */
export const stopChat = (sessionId: string, turnId?: string) =>
  rawSend<null>('POST', '/api/agent/chat/stop', turnId ? { session_id: sessionId, turn_id: turnId } : { session_id: sessionId })
