// 插件中心分组目录与 P4 扩展治理辅助（保持 PluginCenterCard.tsx <= 450 行）。
import { classifyPluginGroup, PLUGIN_GROUP_META } from '../../api/aiSessionsP3.ts'
import type {
  AgentPluginViewP3,
  PluginEffectiveStatus,
  PluginGovernanceGroup,
} from '../../api/aiSessionsP3.ts'
import type { BadgeProps } from '../../components/ui/badge'

export const STATUS_META: Record<PluginEffectiveStatus, { label: string; tone: BadgeProps['tone'] }> = {
  disabled: { label: '已禁用', tone: 'neutral' },
  active: { label: '已启用', tone: 'success' },
  degraded: { label: '已降级', tone: 'warning' },
  incompatible: { label: '不兼容', tone: 'error' },
}

export const P4_EXTERNAL_PLUGIN_IDS = ['codemode', 'external-mcp', 'ext-compat', 'web-access'] as const
export type P4ExternalPluginId = (typeof P4_EXTERNAL_PLUGIN_IDS)[number]

const P4_EXTERNAL_PLUGIN_ID_SET: ReadonlySet<string> = new Set(P4_EXTERNAL_PLUGIN_IDS)

export interface P4PluginCatalogHint {
  id: P4ExternalPluginId
  badge: string
  governanceNote: string
}

export const P4_PLUGIN_CATALOG_HINTS: Record<P4ExternalPluginId, P4PluginCatalogHint> = {
  codemode: {
    id: 'codemode',
    badge: 'P4 沙箱',
    governanceNote: '仅可调用已授权的只读 MCP 工具。单次运行上限为 20 次调用、30 秒和 64 MiB 内存。',
  },
  'external-mcp': {
    id: 'external-mcp',
    badge: 'P4 扩展',
    governanceNote: '外部 MCP 服务需单独登记并启用。关闭此插件会停用所有外部 MCP 调用。',
  },
  'ext-compat': {
    id: 'ext-compat',
    badge: 'P4 兼容',
    governanceNote: '校验扩展协议兼容矩阵与副本版本一致性。',
  },
  'web-access': {
    id: 'web-access',
    badge: 'P4 出站',
    governanceNote: '仅可通过只读网关访问白名单域名。白名单为空时禁止访问，禁止携带用户私有上下文。',
  },
}

const SECRET_KEY_HINT_RE =
  /(secret|token|password|passwd|api_key|apikey|authorization|cookie|header|credential|private_key)/i

export function findSecretKey(value: unknown): string | null {
  if (!value || typeof value !== 'object') return null
  if (Array.isArray(value)) return value.map(findSecretKey).find(Boolean) ?? null
  for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
    if (SECRET_KEY_HINT_RE.test(k)) return k
    const hit = findSecretKey(v)
    if (hit) return hit
  }
  return null
}

export const fmtPluginConfig = (cfg?: Record<string, unknown>) =>
  !cfg || Object.keys(cfg).length === 0 ? '{}' : JSON.stringify(cfg, null, 2)

export function isP4ExternalPlugin(pluginId: string): pluginId is P4ExternalPluginId {
  return P4_EXTERNAL_PLUGIN_ID_SET.has(pluginId.trim().toLowerCase())
}

export function getP4PluginHint(pluginId: string): P4PluginCatalogHint | null {
  const key = pluginId.trim().toLowerCase()
  return isP4ExternalPlugin(key) ? P4_PLUGIN_CATALOG_HINTS[key] : null
}

/**
 * 在保留 P3 分类规则基础上，确保 P4 四个扩展插件固定归入「外部扩展与遥测」分组。
 */
export function classifyPluginGovernanceGroup(
  plugin: Pick<AgentPluginViewP3, 'plugin_id' | 'category'>,
): PluginGovernanceGroup {
  if (isP4ExternalPlugin(plugin.plugin_id || '')) return 'external'
  return classifyPluginGroup(plugin)
}

export interface GroupedPluginsSection {
  meta: { key: PluginGovernanceGroup; label: string; description: string }
  items: AgentPluginViewP3[]
}

/**
 * 组装插件治理分组；始终保留 `external` 分组以承载受管外部 MCP 服务注册表卡片。
 */
export function buildPluginGovernanceSections(plugins: ReadonlyArray<AgentPluginViewP3>): GroupedPluginsSection[] {
  const map = new Map<PluginGovernanceGroup, AgentPluginViewP3[]>(PLUGIN_GROUP_META.map((g) => [g.key, []]))
  for (const p of plugins) {
    map.get(classifyPluginGovernanceGroup(p))?.push(p)
  }
  return PLUGIN_GROUP_META
    .map((meta) => ({ meta, items: map.get(meta.key) ?? [] }))
    .filter((g) => g.items.length > 0 || g.meta.key === 'external')
}
