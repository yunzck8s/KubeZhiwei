// 知微台 P4 受管外部 MCP 服务治理 API 伴生模块（复用 ./client.ts，不回显明文凭据）。
import { ApiError, rawGet, rawSend } from './client.ts'

export const EXTERNAL_MCP_TRANSPORTS = ['streamable_http', 'sse', 'stdio'] as const
export type ExternalMcpTransport = (typeof EXTERNAL_MCP_TRANSPORTS)[number]

export const EXTERNAL_MCP_DIRECT_TOOLS_MODES = ['search', 'false', 'allowlist', 'true'] as const
export type ExternalMcpDirectToolsMode = (typeof EXTERNAL_MCP_DIRECT_TOOLS_MODES)[number]
export type ExternalMcpDirectToolsWire = ExternalMcpDirectToolsMode | boolean | string[]
export type ExternalMcpHealthStatus = 'healthy' | 'degraded' | 'unhealthy' | 'unknown' | 'disabled'

export const STDIO_COMMAND_TEMPLATES = [
  { id: 'readonly-cmdb-mcp', description: '受管 L3 只读 CMDB 查询模板' },
  { id: 'readonly-git-mcp', description: '受管 L3 只读 Git 仓库浏览模板' },
  { id: 'readonly-docs-mcp', description: '受管 L3 只读文档检索模板' },
] as const
export type StdioCommandTemplateId = (typeof STDIO_COMMAND_TEMPLATES)[number]['id']
export const STDIO_COMMAND_TEMPLATE_IDS: ReadonlySet<string> = new Set(STDIO_COMMAND_TEMPLATES.map((t) => t.id))

export const DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC = 600
export const MAX_EXTERNAL_MCP_IDLE_TIMEOUT_SEC = 3600

export interface ExternalMcpServerView {
  id: string
  name: string
  namespace?: string
  transport: ExternalMcpTransport
  endpoint_url?: string
  command_template_id?: StdioCommandTemplateId | string
  direct_tools_mode: ExternalMcpDirectToolsWire
  direct_tools?: string[]
  approved_readonly_tools: string[]
  health_status?: ExternalMcpHealthStatus | string
  health_error?: string
  idle_timeout_sec: number
  has_secret: boolean
  catalog_schema_sha256?: string
  enabled: boolean
  revision: number
  visible_clusters?: string[]
  visible_users?: string[]
  updated_by?: string
  updated_at?: string
  created_at?: string
  readonly?: boolean
  manageable?: boolean
}

export interface ExternalMcpServerListResponse {
  items: ExternalMcpServerView[]
  can_manage?: boolean
  readonly?: boolean
}

interface ExternalMcpServerFields {
  name: string
  namespace?: string
  transport: ExternalMcpTransport
  endpoint_url?: string
  command_template_id?: string
  direct_tools_mode: ExternalMcpDirectToolsMode
  direct_tools?: string[]
  approved_readonly_tools?: string[]
  visible_users?: string[]
  visible_clusters?: string[]
  idle_timeout_sec: number
  enabled: boolean
  auth_secret?: string
  /** 仅用于防御性拦截自由文本命令，校验器直接拒绝 */
  command?: string
  args?: string[] | string
}

export type ExternalMcpServerCreateRequest = ExternalMcpServerFields
export interface ExternalMcpServerUpdateRequest extends Partial<ExternalMcpServerFields> {
  expected_revision: number
}

export const isExternalMcpConflictError = (err: unknown): err is ApiError => err instanceof ApiError && err.status === 409
export const isAllowlistedStdioTemplate = (id: unknown): id is StdioCommandTemplateId =>
  typeof id === 'string' && STDIO_COMMAND_TEMPLATE_IDS.has(id.trim())

export function normalizeToolList(raw: string | ReadonlyArray<string> | undefined): string[] {
  if (!raw) return []
  const parts = Array.isArray(raw) ? raw : String(raw).split(/[\s,，;；]+/)
  const out: string[] = []
  const seen = new Set<string>()
  for (const part of parts) {
    const clean = String(part).trim()
    if (clean && !seen.has(clean)) { seen.add(clean); out.push(clean) }
  }
  return out
}

export function normalizeDirectToolsMode(value: unknown): ExternalMcpDirectToolsMode {
  if (value === false || value === 'false') return 'false'
  if (value === true || value === 'true') return 'true'
  if (Array.isArray(value) || value === 'allowlist') return 'allowlist'
  return 'search'
}

export function resolveDirectToolsAllowlist(server: Pick<ExternalMcpServerView, 'direct_tools_mode' | 'direct_tools'>): string[] {
  if (Array.isArray(server.direct_tools) && server.direct_tools.length > 0) {
    return normalizeToolList(server.direct_tools)
  }
  return Array.isArray(server.direct_tools_mode) ? normalizeToolList(server.direct_tools_mode) : []
}

export function resolveExternalMcpHealthStatus(server: Pick<ExternalMcpServerView, 'enabled' | 'health_status'>): ExternalMcpHealthStatus {
  if (!server.enabled) return 'disabled'
  const raw = String(server.health_status ?? '').toLowerCase()
  if (raw === 'healthy' || raw === 'ok' || raw === 'active') return 'healthy'
  if (raw === 'degraded' || raw === 'warning') return 'degraded'
  if (raw === 'unhealthy' || raw === 'error' || raw === 'down' || raw === 'failed') return 'unhealthy'
  return 'unknown'
}

export function formatCatalogSchemaPrefix(sha256?: string, len = 12): string {
  const clean = (sha256 ?? '').trim()
  if (!clean) return '—'
  return clean.length > len ? clean.slice(0, len) : clean
}

function hasFreeTextCommand(req: { command?: unknown; args?: unknown }): boolean {
  if (req.command !== undefined && req.command !== null && String(req.command).trim() !== '') return true
  if (Array.isArray(req.args)) return req.args.some((a) => String(a ?? '').trim().length > 0)
  return typeof req.args === 'string' && req.args.trim().length > 0
}

function isValidHttpUrl(raw: string): boolean {
  try {
    const u = new URL(raw)
    return u.protocol === 'http:' || u.protocol === 'https:'
  } catch { return false }
}

const TEMPLATE_ERR = `stdio 仅允许受管命令模板：${STDIO_COMMAND_TEMPLATES.map((t) => t.id).join('、')}。`

export function validateExternalMcpServerInput(
  req: Partial<ExternalMcpServerCreateRequest> & { expected_revision?: number },
  options: { isCreate: boolean },
): string | null {
  if (hasFreeTextCommand(req)) return `stdio 传输禁止自由文本命令或参数。${TEMPLATE_ERR}`
  if ((options.isCreate || req.name !== undefined) && !String(req.name ?? '').trim()) return '请输入外部 MCP 服务名称。'
  if (!options.isCreate && (!Number.isInteger(req.expected_revision) || Number(req.expected_revision) < 0)) {
    return '缺少有效的 expected_revision 版本号。'
  }
  if (options.isCreate || req.transport !== undefined) {
    const { transport } = req
    if (!transport || !EXTERNAL_MCP_TRANSPORTS.includes(transport)) return '传输协议仅支持 streamable_http、sse 或 stdio。'
    if (transport === 'stdio') {
      if (!isAllowlistedStdioTemplate(req.command_template_id)) return TEMPLATE_ERR
    } else {
      const endpointVal = req.endpoint_url
      if ((options.isCreate || endpointVal !== undefined) && !isValidHttpUrl(String(endpointVal ?? '').trim())) {
        return `${transport} 传输必须填写合法的 http:// 或 https:// 端点 URL。`
      }
      if (req.command_template_id !== undefined && String(req.command_template_id).trim() !== '') {
        return `${transport} 传输不支持 stdio 命令模板字段。`
      }
    }
  } else if (req.command_template_id !== undefined && req.command_template_id !== '' && !isAllowlistedStdioTemplate(req.command_template_id)) {
    return TEMPLATE_ERR
  }
  if (options.isCreate || req.direct_tools_mode !== undefined) {
    if (!req.direct_tools_mode || !EXTERNAL_MCP_DIRECT_TOOLS_MODES.includes(req.direct_tools_mode)) {
      return 'direct_tools_mode 仅支持 search、false、allowlist 或 true。'
    }
    if (req.direct_tools_mode === 'allowlist' && normalizeToolList(req.direct_tools).length === 0) {
      return 'allowlist 模式请至少填写一个工具名。'
    }
  }
  if (options.isCreate || req.idle_timeout_sec !== undefined) {
    const timeout = Number(req.idle_timeout_sec)
    if (!Number.isInteger(timeout) || timeout <= 0 || timeout > MAX_EXTERNAL_MCP_IDLE_TIMEOUT_SEC) {
      return `空闲回收超时须为 1–${MAX_EXTERNAL_MCP_IDLE_TIMEOUT_SEC} 秒之间的整数。`
    }
  }
  return null
}

/** 强制剥离任何意外回显的明文/密文凭据字段，仅保留 has_secret 布尔状态。 */
export function sanitizeExternalMcpServerView(raw: Record<string, unknown>): ExternalMcpServerView {
  const tRaw = String(raw.transport ?? 'streamable_http')
  const transport: ExternalMcpTransport = EXTERNAL_MCP_TRANSPORTS.includes(tRaw as ExternalMcpTransport)
    ? (tRaw as ExternalMcpTransport)
    : 'streamable_http'
  const rawAllowlist = Array.isArray(raw.direct_tools)
    ? raw.direct_tools
    : Array.isArray(raw.direct_tool_allowlist)
      ? raw.direct_tool_allowlist
      : Array.isArray(raw.direct_tools_mode) ? raw.direct_tools_mode : undefined
  const allowlist = rawAllowlist ? normalizeToolList(rawAllowlist as string[]) : undefined
  const optStr = (v: unknown) => (typeof v === 'string' && v ? v : undefined)
  const optArr = (v: unknown) => (Array.isArray(v) ? (v as string[]) : undefined)
  return {
    id: String(raw.id ?? ''),
    name: String(raw.name ?? ''),
    namespace: optStr(raw.namespace),
    transport,
    endpoint_url: transport !== 'stdio' ? optStr(raw.endpoint_url ?? raw.endpoint) : undefined,
    command_template_id: transport === 'stdio' ? optStr(raw.command_template_id) : undefined,
    direct_tools_mode: normalizeDirectToolsMode(raw.direct_tools_mode),
    ...(allowlist && allowlist.length > 0 ? { direct_tools: allowlist } : {}),
    approved_readonly_tools: normalizeToolList(optArr(raw.approved_readonly_tools)),
    health_status: typeof raw.health_status === 'string' ? raw.health_status : undefined,
    health_error: optStr(raw.health_error ?? raw.health_reason),
    idle_timeout_sec: typeof raw.idle_timeout_sec === 'number' && raw.idle_timeout_sec > 0
      ? raw.idle_timeout_sec : DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC,
    has_secret: Boolean(raw.has_secret),
    catalog_schema_sha256: typeof raw.catalog_schema_sha256 === 'string' ? raw.catalog_schema_sha256 : undefined,
    enabled: Boolean(raw.enabled),
    revision: typeof raw.revision === 'number' && Number.isFinite(raw.revision) ? raw.revision : 0,
    visible_clusters: optArr(raw.visible_clusters ?? raw.cluster_scope),
    visible_users: optArr(raw.visible_users ?? raw.user_scope),
    updated_by: typeof raw.updated_by === 'string' ? raw.updated_by : undefined,
    updated_at: typeof raw.updated_at === 'string' ? raw.updated_at : undefined,
    created_at: typeof raw.created_at === 'string' ? raw.created_at : undefined,
    readonly: typeof raw.readonly === 'boolean' ? raw.readonly : undefined,
    manageable: typeof raw.manageable === 'boolean' ? raw.manageable : undefined,
  }
}

function buildSafePayload(req: ExternalMcpServerCreateRequest | ExternalMcpServerUpdateRequest): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  if (req.name !== undefined) out.name = req.name.trim()
  if (req.namespace !== undefined) out.namespace = req.namespace.trim()
  if (req.transport !== undefined) out.transport = req.transport
  if (req.transport === 'stdio') out.command_template_id = String(req.command_template_id ?? '').trim()
  else if (req.endpoint_url !== undefined) out.endpoint_url = req.endpoint_url.trim()
  if (req.direct_tools_mode !== undefined) {
    out.direct_tools_mode = req.direct_tools_mode
    if (req.direct_tools_mode === 'allowlist') out.direct_tools = normalizeToolList(req.direct_tools)
    else if (req.direct_tools !== undefined) out.direct_tools = []
  }
  if (req.approved_readonly_tools !== undefined) out.approved_readonly_tools = normalizeToolList(req.approved_readonly_tools)
  if (req.visible_users !== undefined) out.visible_users = normalizeToolList(req.visible_users)
  if (req.visible_clusters !== undefined) out.visible_clusters = normalizeToolList(req.visible_clusters)
  if (req.idle_timeout_sec !== undefined) out.idle_timeout_sec = req.idle_timeout_sec
  if (req.enabled !== undefined) out.enabled = Boolean(req.enabled)
  if (typeof req.auth_secret === 'string' && req.auth_secret.trim().length > 0) out.auth_secret = req.auth_secret.trim()
  if ('expected_revision' in req && req.expected_revision !== undefined) out.expected_revision = req.expected_revision
  return out
}

export async function listExternalMcpServers(): Promise<ExternalMcpServerListResponse> {
  const data = await rawGet<
    ExternalMcpServerListResponse | { servers?: ExternalMcpServerView[]; can_manage?: boolean; readonly?: boolean } | ExternalMcpServerView[]
  >('/api/agent/external-mcp-servers')
  const mapList = (list: unknown[]) => list.map((item) => sanitizeExternalMcpServerView((item ?? {}) as Record<string, unknown>))
  if (Array.isArray(data)) return { items: mapList(data) }
  const rawItems = data && typeof data === 'object' && 'items' in data && Array.isArray(data.items)
    ? data.items
    : data && typeof data === 'object' && 'servers' in data && Array.isArray(data.servers) ? data.servers : []
  return {
    items: mapList(rawItems),
    can_manage: typeof data?.can_manage === 'boolean' ? data.can_manage : undefined,
    readonly: typeof data?.readonly === 'boolean' ? data.readonly : undefined,
  }
}

export async function createExternalMcpServer(req: ExternalMcpServerCreateRequest): Promise<ExternalMcpServerView> {
  const err = validateExternalMcpServerInput(req, { isCreate: true })
  if (err) throw new Error(err)
  return sanitizeExternalMcpServerView(
    (await rawSend<Record<string, unknown>>('POST', '/api/agent/external-mcp-servers', buildSafePayload(req))) ?? {},
  )
}

export async function updateExternalMcpServer(id: string, req: ExternalMcpServerUpdateRequest): Promise<ExternalMcpServerView> {
  const cleanId = id.trim()
  if (!cleanId) throw new Error('缺少外部 MCP 服务 ID。')
  const err = validateExternalMcpServerInput(req, { isCreate: false })
  if (err) throw new Error(err)
  return sanitizeExternalMcpServerView(
    (await rawSend<Record<string, unknown>>('PUT', `/api/agent/external-mcp-servers/${encodeURIComponent(cleanId)}`, buildSafePayload(req))) ?? {},
  )
}
