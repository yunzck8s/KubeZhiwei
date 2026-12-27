// 纯函数：审计操作主体归因与跨表来源分类（零 React/DOM 依赖，供 AuditTab、AuditLog 与 node:test 共用）。

export type AuditSourceFilter = 'all' | 'human' | 'ai' | 'system'

export interface AuditActorLike {
  actor?: string | null
  user_id?: string | null
  actor_type?: string | null
  via_agent?: boolean | null
  action?: string | null
}

export interface HostAuditActorDisplay {
  text: string
  badge?: string
  badgeTone?: 'info' | 'warning' | 'neutral'
  isAi: boolean
  isLegacyAi: boolean
  isSystem: boolean
}

export interface PlatformAuditActorDisplay {
  text: string
  badge?: string
  badgeTone?: 'info' | 'warning' | 'neutral'
  tooltip?: string
  kind: 'human' | 'ai' | 'system' | 'legacy_unattributed' | 'unknown'
}

export const AUDIT_SOURCE_OPTIONS: ReadonlyArray<{ value: AuditSourceFilter; label: string }> = [
  { value: 'all', label: '全部来源' },
  { value: 'human', label: '人工直连' },
  { value: 'ai', label: 'AI 代操作' },
  { value: 'system', label: '系统自动' },
]

export const LEGACY_UNATTRIBUTED_TOOLTIP = '旧版本未归因的内部回调'

/**
 * 判定主机命令审计记录是否由 AI 发起或代操作。
 * 兼容 031 迁移新增的 via_agent 字段、ai_* 动作前缀及历史 ai-agent 固定主体。
 */
export function isAiHostAuditRecord(record: AuditActorLike): boolean {
  if (record.via_agent === true) return true
  if (typeof record.action === 'string' && record.action.startsWith('ai_')) return true
  if (record.actor === 'ai-agent') return true
  return false
}

export function classifyAuditSource(
  record: AuditActorLike,
): 'human' | 'ai' | 'system' | 'legacy_unattributed' {
  const actor = (record.actor ?? '').trim()
  const actorType = (record.actor_type ?? '').trim().toLowerCase()

  if (actor === 'anonymous') {
    return 'legacy_unattributed'
  }
  if (actorType === 'system' || actorType === 'service' || actor.startsWith('system:')) {
    return 'system'
  }
  if (actorType === 'human_via_ai' || isAiHostAuditRecord(record)) {
    return 'ai'
  }
  return 'human'
}

export function matchesAuditSourceFilter(record: AuditActorLike, filter: AuditSourceFilter): boolean {
  if (!filter || filter === 'all') return true
  const source = classifyAuditSource(record)
  if (filter === 'ai') return source === 'ai'
  if (filter === 'system') return source === 'system' || source === 'legacy_unattributed'
  return source === 'human'
}

/** 格式化主机审计操作主体展示（`alice (via AI)` / `AI 诊断助手 (历史)` / `system:*` / `人工运维`）。 */
export function formatHostAuditActorLabel(record: AuditActorLike): HostAuditActorDisplay {
  const actor = (record.actor ?? '').trim()
  const actorType = (record.actor_type ?? '').trim().toLowerCase()

  if (actor === 'ai-agent') {
    return {
      text: 'AI 诊断助手 (历史)',
      badge: '历史 AI',
      badgeTone: 'neutral',
      isAi: true,
      isLegacyAi: true,
      isSystem: false,
    }
  }
  if (actorType === 'system' || actorType === 'service' || actor.startsWith('system:')) {
    return {
      text: actor || 'system',
      badge: '系统自动',
      badgeTone: 'neutral',
      isAi: false,
      isLegacyAi: false,
      isSystem: true,
    }
  }
  if (actorType === 'human_via_ai' || isAiHostAuditRecord(record)) {
    const base = actor || (record.user_id ?? '').trim() || '未知用户'
    return {
      text: `${base} (via AI)`,
      badge: 'via AI',
      badgeTone: 'info',
      isAi: true,
      isLegacyAi: false,
      isSystem: false,
    }
  }
  return {
    text: actor || (record.user_id ?? '').trim() || 'admin',
    badge: '人工运维',
    badgeTone: 'neutral',
    isAi: false,
    isLegacyAi: false,
    isSystem: false,
  }
}

/** 格式化平台审计 / AI 工具审计操作人展示。 */
export function formatPlatformAuditActor(record: AuditActorLike): PlatformAuditActorDisplay {
  const actor = (record.actor ?? '').trim()
  const userId = (record.user_id ?? '').trim()
  const actorType = (record.actor_type ?? '').trim().toLowerCase()

  if (actor === 'anonymous') {
    return {
      text: '历史未归因',
      badge: '历史未归因',
      badgeTone: 'warning',
      tooltip: LEGACY_UNATTRIBUTED_TOOLTIP,
      kind: 'legacy_unattributed',
    }
  }
  if (actorType === 'system' || actorType === 'service' || actor.startsWith('system:')) {
    return {
      text: actor || userId || 'system',
      badge: '系统自动',
      badgeTone: 'neutral',
      tooltip: '平台无人值守任务或定时作业自动执行',
      kind: 'system',
    }
  }
  const displayName = actor || userId
  if (!displayName) {
    return { text: '-', kind: 'unknown' }
  }
  if (record.via_agent === true || actorType === 'human_via_ai') {
    return {
      text: displayName,
      badge: 'via AI',
      badgeTone: 'info',
      tooltip: `${displayName} 通过知微 AI 助手代操作执行`,
      kind: 'ai',
    }
  }
  return {
    text: displayName,
    kind: 'human',
  }
}

export function buildAuditCrossNavUrl(
  target: 'platform' | 'ai' | 'host',
  sessionId: string,
): string {
  const sid = sessionId.trim()
  if (target === 'host') {
    return sid
      ? `/hosts?tab=audit&session_id=${encodeURIComponent(sid)}`
      : '/hosts?tab=audit'
  }
  const params = new URLSearchParams({ tab: target })
  if (sid) params.set('session_id', sid)
  return `/audit-log?${params.toString()}`
}
