// 知微台 P3 会话树、工作区检查点、有界盯盘与插件中心 API 伴生模块。
// 复用 ./client.ts 信封解包与 ./aiPlugins.ts 已有插件接口，不触碰近上限的 ./ai.ts。
import { ApiError, rawGet, rawSend } from './client.ts'
import type {
  AgentPluginListResponse,
  AgentPluginUpdateRequest,
  AgentPluginView,
} from './aiPlugins.ts'
import { listAgentPlugins, updateAgentPlugin } from './aiPlugins.ts'

export type { AgentPluginListResponse, AgentPluginUpdateRequest, AgentPluginView }
export { listAgentPlugins, updateAgentPlugin }

// ===== 错误分类辅助 =====
export function extractApiErrorCode(err: unknown): string | undefined {
  if (!err || typeof err !== 'object') return undefined
  const code = (err as { code?: unknown }).code
  return typeof code === 'string' && code.trim() ? code.trim() : undefined
}

export function isConflictError(err: unknown): err is ApiError {
  return err instanceof ApiError && err.status === 409
}

export function isPluginConflictError(err: unknown): boolean {
  return isConflictError(err)
}

export function isBranchConflictError(err: unknown): boolean {
  if (!isConflictError(err)) return false
  const code = extractApiErrorCode(err)
  return code === 'branch_conflict' || err.message.includes('branch_conflict') || err.message.includes('冲突') || !code
}

export function isTurnActiveError(err: unknown): boolean {
  if (!isConflictError(err)) return false
  const code = extractApiErrorCode(err)
  return code === 'turn_active' || err.message.includes('turn_active')
}

export function isLegacyReadonlyError(err: unknown): boolean {
  if (!isConflictError(err)) return false
  const code = extractApiErrorCode(err)
  return code === 'legacy_session_readonly' || err.message.includes('legacy_session_readonly')
}

export function isHashConflictError(err: unknown): boolean {
  if (!isConflictError(err)) return false
  const code = extractApiErrorCode(err)
  return (
    code === 'hash_conflict' ||
    err.message.includes('hash_conflict') ||
    err.message.includes('哈希') ||
    err.message.includes('冲突') ||
    !code
  )
}

// ===== P3-7 插件中心（扩展视图元数据，严禁访问用户私有原文） =====
export type PluginEffectiveStatus = 'disabled' | 'active' | 'degraded' | 'incompatible'
export type PluginGovernanceGroup = 'context' | 'experts' | 'memory' | 'session' | 'external'

export interface PluginReplicaStatus {
  replica_id: string
  version?: string
  status?: PluginEffectiveStatus | string
  reason?: string
}

export interface PluginAggregateStats {
  calls?: number
  success_rate?: number
  avg_latency_ms?: number
  tokens_saved?: number
  added_cost_usd?: number
}

export interface AgentPluginViewP3 extends AgentPluginView {
  version?: string
  source?: string
  license?: string
  capabilities?: string[]
  session_kinds?: string[]
  effective_status?: PluginEffectiveStatus | string
  status?: PluginEffectiveStatus | string
  degraded_reason?: string
  circuit_breaker_reason?: string
  failure_reason?: string
  error_count?: number
  replicas?: PluginReplicaStatus[]
  stats?: PluginAggregateStats
  readonly?: boolean
  manageable?: boolean
}

export interface AgentPluginListResponseP3 {
  plugins: AgentPluginViewP3[]
  sidecar_compat: { min_version: string; protocol: string }
  can_manage?: boolean
  readonly?: boolean
}

export const PLUGIN_GROUP_META: ReadonlyArray<{ key: PluginGovernanceGroup; label: string; description: string }> = [
  { key: 'context', label: '上下文与压缩', description: '工具按需发现、L0 输出折叠与 L1/L2 上下文压缩' },
  { key: 'experts', label: '专家与复核', description: '声明式只读运维专家、DAG 编排与证据核验门禁' },
  { key: 'memory', label: '记忆与经验', description: '个人记忆、团队经验与平台规范' },
  { key: 'session', label: '会话与运维', description: '斜杠命令、安全守卫、分支检查点与盯盘' },
  { key: 'external', label: '外部扩展与遥测', description: '受控外部 MCP、分析沙箱与脱敏 OTel 上报' },
]

export function classifyPluginGroup(plugin: Pick<AgentPluginViewP3, 'plugin_id' | 'category'>): PluginGovernanceGroup {
  const cat = (plugin.category || '').toLowerCase()
  const id = (plugin.plugin_id || '').toLowerCase()
  if (cat === 'context' || id.includes('tool-search') || id.includes('compress') || id.includes('context')) {
    return 'context'
  }
  if (cat === 'experts' || cat === 'verification' || id.includes('expert') || id.includes('verif') || id.includes('grayzone')) {
    return 'experts'
  }
  if (cat === 'memory' || id.includes('memory') || id.includes('dream')) {
    return 'memory'
  }
  if (cat === 'external' || cat === 'observability' || id.includes('mcp') || id.includes('otel') || id.includes('codemode') || id.includes('web')) {
    return 'external'
  }
  return 'session'
}

export function resolvePluginEffectiveStatus(plugin: AgentPluginViewP3): PluginEffectiveStatus {
  const explicit = (plugin.effective_status || plugin.status || '').toLowerCase()
  if (explicit === 'incompatible' || explicit === 'degraded' || explicit === 'active' || explicit === 'disabled') {
    return explicit
  }
  if (!plugin.enabled) return 'disabled'
  if (plugin.circuit_breaker_reason || plugin.degraded_reason || plugin.failure_reason) return 'degraded'
  return 'active'
}

export function listAgentPluginsP3(): Promise<AgentPluginListResponseP3> {
  return listAgentPlugins() as Promise<AgentPluginListResponseP3>
}

export function updateAgentPluginP3(id: string, body: AgentPluginUpdateRequest): Promise<AgentPluginViewP3> {
  return updateAgentPlugin(id, body) as Promise<AgentPluginViewP3>
}

// ===== P3-4 会话树与分支 =====
export interface SessionTreeNode {
  entry_id: string
  parent_id: string | null
  seq: number
  entry_type: string
  role?: string
  turn_id?: string
  summary?: string
  created_at?: string
}

export interface SessionTreeResponse {
  session_id: string
  sdk_session_id?: string
  nodes: SessionTreeNode[]
  active_leaf_entry_id: string | null
  branch_revision: number
  branched: boolean
  active_ancestor_ids: string[]
}

export interface SessionBranchRequest {
  mode: 'fork' | 'switch'
  entry_id: string
  expected_leaf?: string | null
  revision?: number
}

export interface SessionBranchResponse {
  mode: 'fork' | 'switch'
  session_id?: string
  new_session_id?: string
  session?: { id?: string }
  active_leaf_entry_id?: string | null
  branch_revision?: number
  branched?: boolean
}

export const resolveForkedSessionId = (res: SessionBranchResponse): string =>
  res.new_session_id || res.session?.id || res.session_id || ''

export const getSessionTree = (sessionId: string) =>
  rawGet<SessionTreeResponse>(`/api/agent/sessions/${encodeURIComponent(sessionId)}/tree`)

export const branchSession = (sessionId: string, body: SessionBranchRequest) =>
  rawSend<SessionBranchResponse>('POST', `/api/agent/sessions/${encodeURIComponent(sessionId)}/branch`, body)

// ===== P3-5 工作区检查点、Diff 与恢复 =====
export interface CheckpointManifestItem {
  path: string
  action: 'create' | 'modify' | 'delete' | string
  before_sha256?: string
  after_sha256?: string
  size_bytes?: number
}

export type CheckpointSkippedItem = { path: string; reason: string } | string

export function formatSkippedItem(sk: CheckpointSkippedItem): { path: string; reason?: string; key: string } {
  if (typeof sk === 'string') return { path: sk, key: sk }
  return { path: sk.path, reason: sk.reason || undefined, key: `${sk.path}:${sk.reason}` }
}

export interface WorkspaceCheckpoint {
  checkpoint_id: string
  session_id: string
  entry_id?: string
  source_tool?: string
  partial: boolean
  manifest: CheckpointManifestItem[]
  skipped: CheckpointSkippedItem[]
  total_bytes: number
  created_at: string
}

export interface CheckpointListResponse {
  items: WorkspaceCheckpoint[]
  max_checkpoints?: number
  max_bytes?: number
}

export interface CheckpointDiffFile {
  path: string
  action?: string
  status?: string
  diff: string
  current_sha256?: string
  expected_sha256?: string
  sha256?: string
  conflict?: boolean
  sensitive_redacted?: boolean
  redacted?: boolean
}

export interface CheckpointDiffResponse {
  checkpoint_id: string
  partial?: boolean
  skipped?: CheckpointSkippedItem[]
  files: CheckpointDiffFile[]
  expected_hashes?: Record<string, string>
  redacted?: boolean
  external_ops_not_rolled_back?: boolean
  notice?: string
}

export interface CheckpointRestoreRequest {
  confirm: true
  expected_hashes: Record<string, string>
  paths?: string[]
}

export interface CheckpointRestoreResponse {
  checkpoint_id: string
  restored_paths: string[]
  protection_checkpoint_id?: string
  pre_restore_checkpoint?: { checkpoint_id?: string }
  skipped?: CheckpointSkippedItem[]
  partial?: boolean
  external_ops_not_rolled_back: boolean
  notice?: string
}

export const resolveProtectionCheckpointId = (res: CheckpointRestoreResponse): string =>
  res.protection_checkpoint_id || res.pre_restore_checkpoint?.checkpoint_id || ''

export function resolveExpectedHashes(diff: CheckpointDiffResponse): Record<string, string> {
  const out: Record<string, string> = { ...(diff.expected_hashes ?? {}) }
  if (Object.keys(out).length === 0) {
    for (const f of diff.files) {
      const h = f.current_sha256 ?? f.sha256
      if (h) out[f.path] = h
    }
  }
  return out
}

export async function listSessionCheckpoints(sessionId: string): Promise<CheckpointListResponse> {
  const data = await rawGet<CheckpointListResponse | WorkspaceCheckpoint[]>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/checkpoints`,
  )
  if (Array.isArray(data)) return { items: data }
  return {
    items: Array.isArray(data?.items) ? data.items : [],
    max_checkpoints: data?.max_checkpoints,
    max_bytes: data?.max_bytes,
  }
}

export const createSessionCheckpoint = (sessionId: string, body?: { label?: string; entry_id?: string }) =>
  rawSend<WorkspaceCheckpoint>('POST', `/api/agent/sessions/${encodeURIComponent(sessionId)}/checkpoints`, body ?? {})

export const diffSessionCheckpoint = (sessionId: string, checkpointId: string, body?: { paths?: string[] }) =>
  rawSend<CheckpointDiffResponse>('POST', `/api/agent/sessions/${encodeURIComponent(sessionId)}/checkpoints/${encodeURIComponent(checkpointId)}/diff`, body ?? {})

export const restoreSessionCheckpoint = (sessionId: string, checkpointId: string, body: CheckpointRestoreRequest) =>
  rawSend<CheckpointRestoreResponse>('POST', `/api/agent/sessions/${encodeURIComponent(sessionId)}/checkpoints/${encodeURIComponent(checkpointId)}/restore`, body)

// ===== P3-6 有界 /watch 盯盘 =====
export type SessionWatchStatus =
  | 'active' | 'completed' | 'cancelled' | 'expired'
  | 'stopped_budget' | 'stopped_revoked' | 'stopped_error' | string

export interface SessionWatchRound {
  watch_id: string
  round_no: number
  status: 'running' | 'completed' | 'skipped_busy' | 'failed' | 'cancelled' | string
  summary: string
  sampled_at: string
  cost_usd: number
  finished_at?: string
}

export interface SessionWatch {
  watch_id: string
  session_id: string
  owner_user_id?: string
  cluster?: string
  prompt: string
  interval_sec: number
  max_rounds: number
  completed_rounds: number
  max_cost_usd: number
  spent_cost_usd: number
  stop_condition: string
  status: SessionWatchStatus
  expires_at: string
  next_run_at?: string
  stop_reason: string
  rounds?: SessionWatchRound[]
  created_at: string
  updated_at?: string
}

export interface CreateSessionWatchRequest {
  prompt: string
  interval_sec?: number
  max_rounds?: number
  max_cost_usd?: number
  stop_condition?: string
  expires_at?: string
}

export async function listSessionWatches(sessionId: string): Promise<SessionWatch[]> {
  const data = await rawGet<{ items?: SessionWatch[] } | SessionWatch[]>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/watches`,
  )
  if (Array.isArray(data)) return data
  return Array.isArray(data?.items) ? data.items : []
}

export const createSessionWatch = (sessionId: string, body: CreateSessionWatchRequest) =>
  rawSend<SessionWatch>('POST', `/api/agent/sessions/${encodeURIComponent(sessionId)}/watches`, body)

export const cancelSessionWatch = (sessionId: string, watchId: string) =>
  rawSend<SessionWatch>(
    'POST',
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/watches/${encodeURIComponent(watchId)}/cancel`,
    {},
  )

// ===== 字节与时间戳格式化 =====
export function formatBytesCompact(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  if (bytes < 1024) return `${Math.round(bytes)} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MiB`
}

export function isP3DrawerSlashCommand(command: string): 'tree' | 'checkpoint' | 'watch' | null {
  const clean = command.trim().replace(/^\//, '').toLowerCase()
  if (clean === 'tree') return 'tree'
  if (clean === 'checkpoint' || clean === 'rewind') return 'checkpoint'
  if (clean === 'watch') return 'watch'
  return null
}
