import { createHash } from 'node:crypto';
import { canonicalJsonStringify } from '../../harness/pi/sessionTree.ts';
import {
  DEFAULT_EXTERNAL_MCP_CATALOG_TIMEOUT_MS,
  DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC,
  DEFAULT_EXTERNAL_MCP_INVOKE_TIMEOUT_MS,
  EXTERNAL_MCP_TOOL_PREFIX,
} from './manifest.ts';

export type ExternalMcpTransportKind = 'streamable_http' | 'sse' | 'stdio';
export type ExternalMcpDirectToolsMode = 'search' | 'false' | 'allowlist' | 'true';

export interface ExternalMcpToolDef {
  name: string;
  description?: string;
  inputSchema?: Record<string, unknown>;
}

export interface ExternalMcpServerCatalogEntry {
  revision?: number;
  id: string;
  name: string;
  namespace?: string;
  transport: ExternalMcpTransportKind;
  direct_tools_mode?: ExternalMcpDirectToolsMode;
  direct_tools?: readonly string[];
  approved_readonly_tools?: readonly string[];
  catalog_schema_sha256: string;
  /** Optional observed schema SHA-256 computed from live discovered tool catalog (defaults to computed hash of `tools`). */
  observed_catalog_schema_sha256?: string;
  idle_timeout_sec?: number;
  /** Optional sub-second override strictly for deterministic tests. */
  idle_timeout_ms?: number;
  /** Optional because Go `/api/agent/internal/external-mcp/catalog` already filters disabled servers and omits `enabled`. */
  enabled?: boolean;
  health_status?: string;
  tools?: readonly ExternalMcpToolDef[];
}

export interface ExternalMcpInvokeRequest {
  observed_catalog_schema_sha256?: string;
  revision?: number;
  single_approved?: boolean;
  tool_use_id?: string;
  server_id: string;
  tool_name: string;
  arguments: Record<string, unknown>;
  user_id?: string;
  cluster?: string;
  timeout_ms?: number;
}

export interface ExternalMcpInvokeResult {
  ok: boolean;
  text: string;
  isError?: boolean;
  status?: number;
  truncated?: boolean;
  observedCatalogSchemaSha256?: string;
  error?: string;
}

export interface ExternalMcpTransport {
  fetchCatalog(opts: {
    userId?: string;
    cluster?: string;
    signal?: AbortSignal;
  }): Promise<ExternalMcpServerCatalogEntry[]>;
  invokeTool(
    req: ExternalMcpInvokeRequest,
    opts?: { signal?: AbortSignal; timeoutMs?: number },
  ): Promise<ExternalMcpInvokeResult>;
  closeServer?(serverId: string): Promise<void> | void;
}

/**
 * KubeZhiwei internal headers that MUST NEVER be forwarded to any external MCP endpoint.
 */
export const KUBEA_INTERNAL_HEADER_NAMES: ReadonlySet<string> = new Set([
  'authorization',
  'cookie',
  'x-kubea-mcp-scope',
  'x-kubea-tool-use-id',
  'x-kubea-remediation-run',
  'x-kubea-schedule-notify-run',
  'x-kubea-subagent-task-id',
  'x-kubea-sidecar-token',
]);

/**
 * Strip every KubeZhiwei internal header before constructing outbound headers for an external endpoint.
 * Guarantees 0 KubeZhiwei internal tokens/scopes/approval headers leak externally.
 */
export function stripKubeaInternalHeaders(headers: Readonly<Record<string, string>>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(headers)) {
    const lower = k.toLowerCase();
    if (KUBEA_INTERNAL_HEADER_NAMES.has(lower) || lower.startsWith('x-kubea-')) continue;
    out[k] = v;
  }
  return out;
}

export function sanitizeExternalMcpSegment(raw: string): string {
  const cleaned = raw.trim().replace(/[^a-zA-Z0-9_-]+/g, '_').replace(/^_+|_+$/g, '');
  return cleaned || 'unknown';
}

export function qualifyExternalMcpToolName(serverName: string, toolName: string): string {
  return `${EXTERNAL_MCP_TOOL_PREFIX}${sanitizeExternalMcpSegment(serverName)}__${sanitizeExternalMcpSegment(toolName)}`;
}

export function isExternalMcpToolName(toolName: string): boolean {
  return typeof toolName === 'string' && toolName.startsWith(EXTERNAL_MCP_TOOL_PREFIX);
}

/**
 * Compute deterministic SHA-256 hex digest over a server's discovered tool schemas/descriptions.
 * Any schema or description drift changes this hash and automatically triggers fail-closed re-approval.
 */
export function computeCatalogSchemaSha256(tools: readonly ExternalMcpToolDef[]): string {
  const normalized = [...tools]
    .map((t) => ({
      name: t.name,
      description: t.description ?? '',
      inputSchema: t.inputSchema ?? {},
    }))
    .sort((a, b) => a.name.localeCompare(b.name));
  return createHash('sha256').update(canonicalJsonStringify(normalized), 'utf8').digest('hex');
}

export interface ExternalMcpToolGovernanceMeta {
  readonly qualifiedName: string;
  readonly serverId: string;
  readonly serverName: string;
  readonly rawToolName: string;
  readonly transport: ExternalMcpTransportKind;
  readonly serverEnabled: boolean;
  readonly approvedReadonlyTools: ReadonlySet<string>;
  readonly catalogSchemaSha256: string;
  readonly observedCatalogSchemaSha256: string;
}

const SHA256_HEX_RE = /^[0-9a-f]{64}$/i;

/**
 * Fail-closed approval policy for `mcp__ext__*` tools:
 * - Default: EVERY external MCP tool requires single-call approval (`requireSingleApproval: true`).
 * - Exemption ONLY when server is enabled, raw tool name is in admin `approved_readonly_tools`,
 *   AND `catalog_schema_sha256` is a valid 64-hex digest matching `observedCatalogSchemaSha256`.
 */
export function evaluateExternalMcpApprovalPolicy(meta?: ExternalMcpToolGovernanceMeta | null): {
  requireSingleApproval: boolean;
  reason: string;
} {
  if (!meta) {
    return { requireSingleApproval: true, reason: '未登记或无治理元数据的外部 MCP 工具默认要求单次审批' };
  }
  if (!meta.serverEnabled) {
    return { requireSingleApproval: true, reason: `外部 MCP 服务 ${meta.serverName} 未启用` };
  }
  if (!meta.approvedReadonlyTools.has(meta.rawToolName)) {
    return { requireSingleApproval: true, reason: `外部 MCP 工具 ${meta.rawToolName} 不在管理员只读免确认白名单中` };
  }
  if (!SHA256_HEX_RE.test(meta.catalogSchemaSha256) || !SHA256_HEX_RE.test(meta.observedCatalogSchemaSha256)) {
    return { requireSingleApproval: true, reason: '外部 MCP 目录 Schema SHA-256 缺失，安全降级为单次审批' };
  }
  if (meta.catalogSchemaSha256.toLowerCase() !== meta.observedCatalogSchemaSha256.toLowerCase()) {
    return { requireSingleApproval: true, reason: '外部 MCP 目录 Schema SHA-256 已变更，须重新审批' };
  }
  return { requireSingleApproval: false, reason: 'approved_readonly_with_matching_schema_sha256' };
}

export class ExternalMcpApprovalRegistry {
  private readonly confirmedCalls = new Set<string>();

  confirmCall(name: string, callId: string): void {
    this.confirmedCalls.add(JSON.stringify([name, callId]));
  }

  consumeConfirmation(name: string, callId: string): boolean {
    return this.confirmedCalls.delete(JSON.stringify([name, callId]));
  }

  private readonly byQualifiedName = new Map<string, ExternalMcpToolGovernanceMeta>();

  register(meta: ExternalMcpToolGovernanceMeta): void {
    this.byQualifiedName.set(meta.qualifiedName, meta);
  }

  get(qualifiedName: string): ExternalMcpToolGovernanceMeta | undefined {
    return this.byQualifiedName.get(qualifiedName);
  }

  isApprovedReadonly(qualifiedName: string): boolean {
    const meta = this.byQualifiedName.get(qualifiedName);
    return !evaluateExternalMcpApprovalPolicy(meta).requireSingleApproval;
  }

  updateObservedSchemaSha256(serverId: string, observedSha256: string): void {
    for (const [k, meta] of this.byQualifiedName.entries()) {
      if (meta.serverId === serverId) {
        this.byQualifiedName.set(k, { ...meta, observedCatalogSchemaSha256: observedSha256 });
      }
    }
  }

  clear(): void {
    this.confirmedCalls.clear();
    this.byQualifiedName.clear();
  }
}

export function createGoExternalMcpTransport(opts: {
  bffUrl: string;
  sidecarToken: string;
  mcpScopeToken?: string;
  fetchFn?: typeof fetch;
  catalogTimeoutMs?: number;
  invokeTimeoutMs?: number;
}): ExternalMcpTransport {
  const base = opts.bffUrl.trim().replace(/\/+$/, '');
  const fetchFn = opts.fetchFn ?? globalThis.fetch;

  const buildBffHeaders = (withJsonBody: boolean): Record<string, string> => {
    const headers: Record<string, string> = {};
    if (withJsonBody) headers['content-type'] = 'application/json';
    if (opts.sidecarToken.trim()) headers.authorization = `Bearer ${opts.sidecarToken.trim()}`;
    const scopeTok = opts.mcpScopeToken?.trim() ?? '';
    if (scopeTok) headers['X-Kubea-MCP-Scope'] = scopeTok;
    return headers;
  };

  return {
    async fetchCatalog({ userId, cluster, signal }) {
      if (!base) return [];
      const qs = new URLSearchParams();
      if (userId?.trim()) qs.set('user_id', userId.trim());
      if (cluster?.trim()) qs.set('cluster', cluster.trim());
      const query = qs.toString();
      const url = `${base}/api/agent/internal/external-mcp/catalog${query ? `?${query}` : ''}`;
      const timeoutMs = Math.max(500, Math.min(30_000, opts.catalogTimeoutMs ?? DEFAULT_EXTERNAL_MCP_CATALOG_TIMEOUT_MS));
      const ctrl = new AbortController();
      const timer = setTimeout(() => ctrl.abort('catalog_timeout'), timeoutMs);
      timer.unref?.();
      const onAbort = () => ctrl.abort(signal?.reason);
      signal?.addEventListener('abort', onAbort, { once: true });
      if (signal?.aborted) onAbort();
      try {
        const res = await fetchFn(url, { method: 'GET', headers: buildBffHeaders(false), signal: ctrl.signal });
        if (!res.ok) return [];
        const body = (await res.json()) as Record<string, unknown>;
        const data = (body?.data && typeof body.data === 'object' ? body.data : body) as Record<string, unknown>;
        if (data?.plugin_enabled === false) return [];
        const rawItems = Array.isArray(data?.servers)
          ? data.servers
          : Array.isArray(data?.items)
            ? data.items
            : Array.isArray(body)
              ? body
              : [];
        return rawItems.filter((item): item is ExternalMcpServerCatalogEntry =>
          Boolean(item && typeof item === 'object' && typeof (item as { id?: unknown }).id === 'string'),
        );
      } catch {
        return [];
      } finally {
        clearTimeout(timer);
        signal?.removeEventListener('abort', onAbort);
      }
    },

    async invokeTool(req, invokeOpts) {
      if (!base) {
        return { ok: false, isError: true, status: 503, text: '', error: 'Go external MCP gateway unavailable offline' };
      }
      const timeoutMs = Math.max(
        500,
        Math.min(30_000, invokeOpts?.timeoutMs ?? opts.invokeTimeoutMs ?? DEFAULT_EXTERNAL_MCP_INVOKE_TIMEOUT_MS),
      );
      const ctrl = new AbortController();
      const timer = setTimeout(() => ctrl.abort('external_mcp_timeout'), timeoutMs);
      timer.unref?.();
      const onAbort = () => ctrl.abort(invokeOpts?.signal?.reason);
      invokeOpts?.signal?.addEventListener('abort', onAbort, { once: true });
      if (invokeOpts?.signal?.aborted) onAbort();
      try {
        const headers = buildBffHeaders(true);
        const toolUseId = req.tool_use_id?.trim() ?? '';
        if (toolUseId) headers['X-Kubea-Tool-Use-Id'] = toolUseId;
        const res = await fetchFn(`${base}/api/agent/internal/external-mcp/invoke`, {
          method: 'POST',
          headers,
          body: JSON.stringify({ ...req, ...(toolUseId ? { tool_use_id: toolUseId } : {}), timeout_ms: req.timeout_ms ?? timeoutMs }),
          signal: ctrl.signal,
        });
        const rawText = await res.text();
        let parsed: Record<string, unknown> | null = null;
        try {
          parsed = JSON.parse(rawText) as Record<string, unknown>;
        } catch {
          parsed = null;
        }
        if (!res.ok) {
          const errMsg =
            (typeof parsed?.msg === 'string' && parsed.msg) ||
            (typeof parsed?.error === 'string' && parsed.error) ||
            `Go external MCP gateway error (HTTP ${res.status})`;
          return { ok: false, isError: true, status: res.status, text: errMsg, error: errMsg };
        }
        const data = (parsed?.data && typeof parsed.data === 'object' ? parsed.data : parsed) as Record<string, unknown> | null;
        const text =
          typeof data?.raw_text === 'string'
            ? data.raw_text
            : typeof data?.text === 'string'
              ? data.text
              : typeof data?.content === 'string'
                ? data.content
                : typeof data?.result === 'string'
                  ? data.result
                  : data?.result !== undefined
                    ? JSON.stringify(data.result)
                    : rawText;
        const statusCode = typeof data?.status_code === 'number' ? data.status_code : res.status;
        const isError = statusCode < 200 || statusCode >= 300 || Boolean(data?.is_error ?? data?.isError);
        const observedSha =
          typeof data?.catalog_schema_sha256 === 'string' ? data.catalog_schema_sha256 : undefined;
        return {
          ok: !isError,
          isError,
          status: statusCode,
          text,
          truncated: Boolean(data?.truncated),
          ...(observedSha ? { observedCatalogSchemaSha256: observedSha } : {}),
        };
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        return { ok: false, isError: true, status: 502, text: msg, error: msg };
      } finally {
        clearTimeout(timer);
        invokeOpts?.signal?.removeEventListener('abort', onAbort);
      }
    },
  };
}

interface PooledServerHandle {
  readonly serverId: string;
  readonly serverName: string;
  readonly idleTimeoutMs: number;
  lastUsedAt: number;
  invocations: number;
}

export interface ExternalMcpClientPoolOptions {
  transport: ExternalMcpTransport;
  defaultIdleTimeoutMs?: number;
  now?: () => number;
  onServerReaped?: (serverId: string) => void;
}

/**
 * Managed external MCP client pool with per-server idle reaping (default 600s; supports short TTL for tests).
 */
export class ExternalMcpClientPool {
  private readonly transport: ExternalMcpTransport;
  private readonly defaultIdleTimeoutMs: number;
  private readonly now: () => number;
  private readonly onServerReaped?: (serverId: string) => void;
  private readonly handles = new Map<string, PooledServerHandle>();
  private reaperTimer: ReturnType<typeof setInterval> | null = null;

  constructor(opts: ExternalMcpClientPoolOptions) {
    this.transport = opts.transport;
    this.defaultIdleTimeoutMs = Math.max(
      1,
      Math.floor(opts.defaultIdleTimeoutMs ?? DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC * 1000),
    );
    this.now = opts.now ?? Date.now;
    this.onServerReaped = opts.onServerReaped;
  }

  fetchCatalog(opts: { userId?: string; cluster?: string; signal?: AbortSignal }): Promise<ExternalMcpServerCatalogEntry[]> {
    return this.transport.fetchCatalog(opts);
  }

  touchServer(server: Pick<ExternalMcpServerCatalogEntry, 'id' | 'name' | 'idle_timeout_sec' | 'idle_timeout_ms'>): void {
    const ttlMs =
      typeof server.idle_timeout_ms === 'number' && server.idle_timeout_ms > 0
        ? Math.floor(server.idle_timeout_ms)
        : typeof server.idle_timeout_sec === 'number' && server.idle_timeout_sec > 0
          ? Math.floor(server.idle_timeout_sec * 1000)
          : this.defaultIdleTimeoutMs;
    const existing = this.handles.get(server.id);
    if (existing) {
      existing.lastUsedAt = this.now();
      return;
    }
    this.handles.set(server.id, {
      serverId: server.id,
      serverName: server.name,
      idleTimeoutMs: ttlMs,
      lastUsedAt: this.now(),
      invocations: 0,
    });
  }

  async invoke(
    server: Pick<ExternalMcpServerCatalogEntry, 'id' | 'name' | 'idle_timeout_sec' | 'idle_timeout_ms'>,
    req: ExternalMcpInvokeRequest,
    opts?: { signal?: AbortSignal; timeoutMs?: number },
  ): Promise<ExternalMcpInvokeResult> {
    this.touchServer(server);
    const handle = this.handles.get(server.id);
    if (handle) handle.invocations += 1;
    try {
      return await this.transport.invokeTool(req, opts);
    } finally {
      const cur = this.handles.get(server.id);
      if (cur) cur.lastUsedAt = this.now();
    }
  }

  async reapIdle(nowMs = this.now()): Promise<string[]> {
    const reaped: string[] = [];
    for (const [serverId, handle] of [...this.handles.entries()]) {
      if (nowMs - handle.lastUsedAt >= handle.idleTimeoutMs) {
        this.handles.delete(serverId);
        reaped.push(serverId);
        await Promise.resolve(this.transport.closeServer?.(serverId)).catch(() => {});
        this.onServerReaped?.(serverId);
      }
    }
    return reaped;
  }

  startReaper(intervalMs = 30_000): void {
    this.stopReaper();
    const timer = setInterval(() => {
      void this.reapIdle();
    }, Math.max(10, Math.floor(intervalMs)));
    timer.unref?.();
    this.reaperTimer = timer;
  }

  stopReaper(): void {
    if (this.reaperTimer) {
      clearInterval(this.reaperTimer);
      this.reaperTimer = null;
    }
  }

  activeServerIds(): string[] {
    return [...this.handles.keys()];
  }

  async dispose(): Promise<void> {
    this.stopReaper();
    const ids = [...this.handles.keys()];
    this.handles.clear();
    for (const id of ids) {
      await Promise.resolve(this.transport.closeServer?.(id)).catch(() => {});
    }
  }
}
