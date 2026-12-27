// 知微台记忆体系 V4 API：个人记忆偏好、Dream 整理任务、团队经验隔离与反馈、记忆召回/写入事件类型。
import { rawGet, rawSend } from './client.ts'
import type { TroubleshootingExperience } from './aiExperiences.ts'

export type MemorySourceKind = 'manual' | 'agent_tool' | 'auto_extract' | 'dream' | 'hygiene'

export type MemoryDreamScope = 'personal' | 'system'

export interface PersonalMemoryPreferences {
  auto_memory_enabled: boolean
  hygiene_enabled: boolean
  revision: number
}

export interface DreamGovernanceSuggestion {
  kind: 'expired' | 'stale' | 'duplicate' | string
  experience_id: string
  related_experience_id?: string
  title: string
  reason: string
}

export interface MemoryDreamRun {
  run_id: string
  scope: MemoryDreamScope | string
  user_id?: string
  status: 'running' | 'succeeded' | 'failed' | 'skipped' | string
  checked?: boolean
  conflict_count?: number
  skipped_count?: number
  failed_count?: number
  elapsed_ms?: number
  scanned_memories?: number
  archived_count?: number
  merged_count?: number
  scanned_sessions?: number
  proposed_count: number
  deduped_count: number
  governance_suggestions?: DreamGovernanceSuggestion[]
  started_at: string
  finished_at?: string
  error_msg?: string
}

export interface TriggerMemoryDreamRunRequest {
  scope: MemoryDreamScope
  force?: boolean
}

export interface MemoryRecalledItem {
  id: string
  revision?: number
  namespace_scope?: string
  reason?: string
  layer: 'personal' | 'experience'
  kind: string
  title: string
  category?: string
  cluster_scope?: string
  score?: number
  tags?: string[]
  verified_at?: string
  expires_at?: string
}

export interface MemorySavedItem {
  id?: string
  destination?: 'memory' | 'inbox'
  operation?: 'create' | 'update' | 'correct' | 'extend' | 'invalidate' | 'conflict'
  kind?: string
  title?: string
  source_kind?: MemorySourceKind | string
  confidence?: number
  revision?: number
}

export function memoryOperationLabel(item: MemorySavedItem) {
  switch (item.operation) {
    case 'correct': return '已自动纠正'
    case 'extend': return '已补充'
    case 'invalidate': return '已失效'
    case 'conflict': return '待核对'
    case 'update': return '已更新'
    default: return '已记住'
  }
}

export interface TurnMemoryRecord {
  session_id: string
  turn_id: string
  recalls: MemoryRecalledItem[]
  saved: MemorySavedItem[]
}

export interface MemoryRecalledEventPayload {
  session_id: string
  turn_id: string
  items: MemoryRecalledItem[]
}

export interface MemorySavedEventPayload {
  session_id: string
  turn_id: string
  items: MemorySavedItem[]
}

export interface UndoMemoryRequest {
  session_id: string
  turn_id: string
  id: string
  expected_revision: number
}

export const undoMemory = (body: UndoMemoryRequest) =>
  rawSend<{ undone: boolean }>('POST', '/api/agent/memories/undo', body)

export type ExperienceFeedbackEventType =
  | 'detail_read'
  | 'explicit_reference'
  | 'cite'
  | 'adopt'
  | 'irrelevant'

export interface ExperienceFeedbackRequest {
  session_id?: string
  turn_id?: string
  event_type: ExperienceFeedbackEventType
  expected_revision: number
}

export interface ExperienceFeedbackResponse {
  experience_id?: string
  recorded?: boolean
  renewed?: boolean
  hit_count?: number
}

export interface QuarantineExperienceRequest {
  expected_revision: number
  reason: string
}

const dreamPreferencePath = '/api/agent/memories/dream/preference'
const dreamRunPath = '/api/agent/memories/dream/run'
const dreamRunsPath = '/api/agent/memories/dream/runs'

export const getPersonalMemoryPreferences = () =>
  rawGet<PersonalMemoryPreferences>(dreamPreferencePath)

export const setPersonalMemoryPreferences = (body: Partial<Omit<PersonalMemoryPreferences, 'revision'>> & { expected_revision: number }) =>
  rawSend<PersonalMemoryPreferences>('PUT', dreamPreferencePath, body)

export const triggerMemoryDreamRun = (body: TriggerMemoryDreamRunRequest) =>
  rawSend<MemoryDreamRun>('POST', dreamRunPath, body)

export async function listMemoryDreamRuns(params?: {
  scope?: MemoryDreamScope
  limit?: number
}): Promise<MemoryDreamRun[]> {
  const data = await rawGet<
    MemoryDreamRun[] | { items?: MemoryDreamRun[]; runs?: MemoryDreamRun[] }
  >(dreamRunsPath, params)
  if (Array.isArray(data)) return data
  if (Array.isArray(data?.items)) return data.items
  if (Array.isArray(data?.runs)) return data.runs
  return []
}

export const quarantineTroubleshootingExperience = (
  id: string,
  body: QuarantineExperienceRequest,
) =>
  rawSend<TroubleshootingExperience>(
    'POST',
    `/api/agent/experiences/${encodeURIComponent(id)}/quarantine`,
    body,
  )

export const recordExperienceFeedback = (
  id: string,
  body: ExperienceFeedbackRequest,
) =>
  rawSend<ExperienceFeedbackResponse>(
    'POST',
    `/api/agent/experiences/${encodeURIComponent(id)}/reference`,
    body,
  )

export interface MemoryPolicy {
  memory_disabled: boolean
  policy_revision: number
}

export const setSessionMemoryPolicy = (id: string, disabled: boolean, revision: number) =>
  rawSend<MemoryPolicy>('PUT', `/api/agent/sessions/${encodeURIComponent(id)}/memory`, {
    memory_disabled: disabled, expected_revision: revision,
  })

export type MemoryGroup = 'active' | 'conflict' | 'inactive'
export type ConflictDecision = 'accept_proposed' | 'keep_mine'
export interface PersonalMemoryConflict {
  proposed_action: 'correct' | 'extend' | 'invalidate'
  proposed_title?: string
  proposed_content?: string
  proposed_tags?: string[]
  reason?: string
  evidence_summary?: string
  base_revision?: number
  detected_at?: string
}

export interface MemoryRevision {
  memory_id?: string
  before?: PersonalMemoryItem
  after?: PersonalMemoryItem
  op: string
  revision: number
  parent_revision?: number
  operation_id?: string
  actor_kind?: string
  reason?: string
  evidence_summary?: string
  created_at: string
  session_id?: string
  turn_id?: string
}

const itemPath = (id: string) => `/api/agent/memories/personal/${encodeURIComponent(id)}`

export const listMemoryRevisions = (id: string, before?: number) =>
  rawGet<MemoryRevision[]>(`${itemPath(id)}/revisions`, { limit: 50, before_revision: before })

export const rollbackMemory = (id: string, revision: number, target: number) =>
  rawSend('POST', `${itemPath(id)}/rollback`, { expected_revision: revision, target_revision: target })

export const restoreMemory = (id: string, revision: number) =>
  rawSend('POST', `${itemPath(id)}/restore`, { expected_revision: revision, confirm_content: true })

export const resolveMemoryConflict = (id: string, revision: number, decision: ConflictDecision) =>
  rawSend('POST', `${itemPath(id)}/resolve-conflict`, { expected_revision: revision, decision })

export interface AgentMemoryFile {
  name: string
  size: number
  mtime: string
  /** 兼容历史 MEMORY.md 索引标记 */
  index: boolean
}

export interface PlatformPolicy {
  claude_md: string
  revision: number
  effective_revision?: number
  degraded?: boolean
  warning?: string
  previous_revision?: number
  previous_claude_md?: string
  claude_md_path?: string
  memory_dir?: string
  files?: AgentMemoryFile[]
}
export const getAgentMemory = () => rawGet<PlatformPolicy>('/api/agent/memory')
export const writeAgentClaudeMd = (body: { expected_revision: PlatformPolicy['revision']; confirm_clear?: boolean } & ({content: string} | { restore_previous: true })) =>
  rawSend<PlatformPolicy>('PUT', '/api/agent/memory/claude-md', body)

export const readAgentMemoryFile = (name: string) =>
  rawGet<{ content: string }>('/api/agent/memory/file', { name })

export const writeAgentMemoryFile = (name: string, content: string) =>
  rawSend<unknown>('PUT', '/api/agent/memory/file', { name, content })

export const deleteAgentMemoryFile = (name: string) =>
  rawSend<unknown>('DELETE', '/api/agent/memory/file', undefined, { name })

// ===== 三层记忆体系：个人长期记忆 & 全局故障排障经验库 =====
export type PersonalMemoryKind = 'instruction' | 'note'
export interface PersonalMemoryItem {
  id: string
  user_id?: string
  kind: PersonalMemoryKind
  title: string
  content: string
  tags: string[]
  created_at?: string
  updated_at?: string
  last_referenced_at?: string
  expires_at?: string
  confidence?: number
  source_kind?: MemorySourceKind | string
  revision: number
  status: 'active' | 'invalidated' | 'contested' | 'archived'
  user_edited?: boolean
  cluster_scope?: string
  namespace_scope?: string
  entity_key?: string
  source_session_id?: string
  source_turn_id?: string
  last_verified_at?: string
  valid_to?: string
  conflict_note?: PersonalMemoryConflict
}
type MemoryDraft = Pick<PersonalMemoryItem, 'kind' | 'title' | 'content' | 'cluster_scope' | 'namespace_scope'> & { tags?: string[]; operation_id?: string }
const personalMemories = '/api/agent/memories/personal'
export const listPersonalMemories = (params?: { kind?: PersonalMemoryKind; q?: string; status?: MemoryGroup | 'all'; source_kind?: string; cluster_scope?: string; namespace_scope?: string }) =>
  rawGet<PersonalMemoryItem[]>(personalMemories, params)
export const createPersonalMemory = (body: MemoryDraft) => rawSend<PersonalMemoryItem>('POST', personalMemories, body)
export const updatePersonalMemory = (id: string, body: Partial<MemoryDraft> & { expected_revision: number }) =>
  rawSend<PersonalMemoryItem>('PUT', `${personalMemories}/${encodeURIComponent(id)}`, body)
export const deletePersonalMemory = (id: string, expectedRevision: number) =>
  rawSend<unknown>('DELETE', `${personalMemories}/${encodeURIComponent(id)}`, undefined, { expected_revision: expectedRevision })
