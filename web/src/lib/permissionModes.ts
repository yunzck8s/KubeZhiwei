import type { PermissionMode } from '../api/ai.ts'

export type UiPermissionMode = 'plan' | 'default' | 'auto' | 'bypassPermissions'
export type PermissionModeIconKind = 'list-checks' | 'hand' | 'shield-terminal' | 'shield-alert'

export interface PermissionModeMeta {
  v: UiPermissionMode
  label: string
  desc: string
  icon: PermissionModeIconKind
  tone: string
  danger?: boolean
  requiresSuperAdmin?: boolean
}

/**
 * 执行权限模式
 * - plan（计划模式）：仅做只读诊断和方案规划
 * - default（请求批准）：写操作、终端命令与集群变更始终询问
 * - auto（帮我批准，默认）：只读直接运行，仅对检测到的风险操作与集群变更请求批准
 * - bypassPermissions（完全访问权限，仅超级管理员）：自动执行工作区、终端与集群操作
 */
export const PERMISSION_MODES: PermissionModeMeta[] = [
  {
    v: 'plan',
    label: '计划模式',
    desc: '只读诊断并制定方案，不执行变更',
    icon: 'list-checks',
    tone: 'var(--cds-text-primary)',
  },
  {
    v: 'default',
    label: '请求批准',
    desc: '写操作、终端与集群变更前始终询问',
    icon: 'hand',
    tone: 'var(--cds-text-primary)',
  },
  {
    v: 'auto',
    label: '帮我批准',
    desc: '仅对风险操作与集群变更请求批准',
    icon: 'shield-terminal',
    tone: 'var(--cds-text-primary)',
  },
  {
    v: 'bypassPermissions',
    label: '完全访问权限',
    desc: '自动执行终端与集群操作，无需询问',
    icon: 'shield-alert',
    tone: 'var(--cds-high)',
    danger: true,
    requiresSuperAdmin: true,
  },
]

export const DEFAULT_PERMISSION_MODE: UiPermissionMode = 'auto'

const LS_KEY = 'ai_chat_permission_mode'

/** 将历史或接口 PermissionMode 规范化为当前 UI 权限模式。 */
export function normalizeUiPermissionMode(
  raw: string | null | undefined,
  allowBypass = true,
): UiPermissionMode {
  switch (raw) {
    case 'default':
    case 'plan':
      return raw
    case 'auto':
    case 'acceptEdits':
    case 'dontAsk':
      return 'auto'
    case 'bypassPermissions':
      return allowBypass ? 'bypassPermissions' : 'auto'
    default:
      return DEFAULT_PERMISSION_MODE
  }
}

/** 读取上次选择；历史旧档位平滑迁移，非超级管理员回落至默认帮我批准 */
export function loadPermissionMode(allowBypass = true): UiPermissionMode {
  try {
    if (typeof localStorage === 'undefined') return DEFAULT_PERMISSION_MODE
    return normalizeUiPermissionMode(localStorage.getItem(LS_KEY), allowBypass)
  } catch {
    return DEFAULT_PERMISSION_MODE
  }
}

export function savePermissionMode(v: PermissionMode): void {
  try {
    if (typeof localStorage === 'undefined') return
    localStorage.setItem(LS_KEY, v)
  } catch {
    // 隐私模式等不可用时静默忽略
  }
}
