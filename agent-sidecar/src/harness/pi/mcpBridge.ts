import { AsyncLocalStorage } from 'node:async_hooks';
import type { AgentTool, AgentToolResult } from '@earendil-works/pi-agent-core';
import { unsafe } from '@earendil-works/pi-schema';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { StreamableHTTPClientTransport } from '@modelcontextprotocol/sdk/client/streamableHttp.js';
import { StdioClientTransport } from '@modelcontextprotocol/sdk/client/stdio.js';
import type { Transport } from '@modelcontextprotocol/sdk/shared/transport.js';
import {
  DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOLS,
  filterMcpAllowedTools,
  isScopedRestricted,
  isUnattendedSystemScope,
  shouldEnableKubernetesMcp,
  type ExecutionScope,
} from '../../chatScope.ts';
import {
  DEFAULT_L0_MAX_BYTES,
  compressOutputL0,
} from '../../plugins/output-compressor/rtkFold.ts';
import {
  K8S_MCP_READONLY_TOOLS,
  KUBEA_MCP_INTERACTIVE_READONLY_TOOLS,
  KUBEA_MCP_K8S_WRITE_TOOLS,
  KUBEA_MCP_MEMORY_WRITE_TOOLS,
  KUBEA_MCP_NOTIFY_TOOLS,
  KUBEA_MCP_READONLY_TOOLS,
  KUBEA_MCP_REMEDIATION_TOOLS,
} from '../../remediationPermissions.ts';

export interface McpToolDefinitionMeta {
  name: string;
  description: string;
  inputSchema: Record<string, unknown>;
}

export interface K8sMcpEndpointConfig {
  type: 'http' | 'stdio';
  url?: string;
  command?: string;
  args?: string[];
  env?: Record<string, string>;
}

export interface McpBridgeTurnOptions {
  kubeaMcpUrl: string;
  kubeaMcpHeaders: Record<string, string>;
  k8sMcp?: K8sMcpEndpointConfig | null;
  scope?: ExecutionScope;
  remediationRunToken?: string;
  scheduleNotifyToken?: string;
  getConfirmedInput?: (toolCallId: string) => Record<string, unknown> | undefined;
  signal?: AbortSignal;
  cacheTtlMs?: number;
  traceparent?: string;
  k8sOutputMaxBytes?: number;
  archiveK8sOutput?: (
    toolName: string,
    rawContent: string,
    sourceTruncated: boolean,
  ) => Promise<{ ok: boolean; refId?: string; archivedBytes?: number }>;
}

export interface McpToolCacheEntry {
  defs: McpToolDefinitionMeta[];
  fetchedAt: number;
}

export class McpHttpAuthError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.name = 'McpHttpAuthError';
    this.status = status;
  }
}

export const DEFAULT_MCP_CACHE_TTL_MS = 10 * 60_000;

interface McpCallContext {
  headers: Record<string, string>;
  toolCallId?: string;
  traceparent?: string;
}

interface PooledHttpClient {
  client: Client;
  transport: Transport;
  activeRefs: number;
  lastUsedAt: number;
}

function extractHttpStatus(err: unknown): number | undefined {
  if (err instanceof McpHttpAuthError) return err.status;
  if (err && typeof err === 'object') {
    const code = (err as { code?: unknown; status?: unknown }).code ?? (err as { status?: unknown }).status;
    if (typeof code === 'number' && code >= 400 && code < 600) return code;
  }
  const msg = err instanceof Error ? err.message : String(err);
  if (/\b403\b|forbidden|missing.*scope|invalid.*scope|expired.*scope/i.test(msg)) return 403;
  if (/\b401\b|unauthorized/i.test(msg)) return 401;
  return undefined;
}

function buildContextAwareFetch(
  baseFetch: typeof fetch,
  getCallContext: () => McpCallContext | undefined,
  forwardKubeaHeaders: boolean,
): typeof fetch {
  return async (input, init) => {
    const ctx = getCallContext();
    let effectiveInit = init;
    if (ctx) {
      const headers = new Headers(init?.headers);
      if (forwardKubeaHeaders) {
        for (const [k, v] of Object.entries(ctx.headers)) {
          headers.set(k, v);
        }
        if (ctx.toolCallId) {
          headers.set('X-Kubea-Tool-Use-Id', ctx.toolCallId);
        }
      }
      if (ctx.traceparent) {
        headers.set('traceparent', ctx.traceparent);
      }
      effectiveInit = { ...init, headers };
    }
    const res = await baseFetch(input, effectiveInit);
    if (res.status === 403 || res.status === 401) {
      const body = await res.clone().text().catch(() => '');
      throw new McpHttpAuthError(
        res.status,
        `MCP HTTP ${res.status}: ${body || res.statusText || 'forbidden'}`,
      );
    }
    return res;
  };
}

function formatMcpResultText(raw: unknown): { text: string; isError: boolean } {
  const obj = (raw ?? {}) as { isError?: boolean; content?: unknown };
  const isError = Boolean(obj.isError);
  const content = obj.content;
  if (Array.isArray(content)) {
    const text = content
      .map((item) => {
        if (!item || typeof item !== 'object') return String(item ?? '');
        const rec = item as { type?: string; text?: string };
        return rec.type === 'text' ? (rec.text ?? '') : JSON.stringify(rec);
      })
      .join('\n');
    return { text, isError: isError || /^ERROR:/i.test(text.trim()) };
  }
  const text = typeof content === 'string' ? content : JSON.stringify(raw ?? {});
  return { text, isError: isError || /^ERROR:/i.test(text.trim()) };
}

/**
 * Determine which discovered `mcp__kubea__*` tools are permitted to be registered for THIS turn.
 * Strictly enforces scope pruning, unattended exclusions, and single-use run tokens (H1 + H2).
 */
export function buildTurnAllowedKubeaToolSet(opts: {
  scope?: ExecutionScope;
  remediationRunToken?: string;
  scheduleNotifyToken?: string;
}): Set<string> {
  if (!opts.scope) {
    return new Set(filterMcpAllowedTools([...DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOLS], undefined));
  }
  const unattended = isUnattendedSystemScope(opts.scope);
  const sysKind = opts.scope.system_kind?.trim();
  const base = new Set<string>([...KUBEA_MCP_READONLY_TOOLS]);
  if (!unattended) {
    base.add('mcp__kubea__host_exec');
    for (const t of KUBEA_MCP_INTERACTIVE_READONLY_TOOLS) base.add(t);
    for (const t of KUBEA_MCP_MEMORY_WRITE_TOOLS) base.add(t);
    for (const t of KUBEA_MCP_K8S_WRITE_TOOLS) base.add(t);
    for (const t of KUBEA_MCP_NOTIFY_TOOLS) base.add(t);
  } else {
    if (sysKind === 'investigate' && opts.remediationRunToken?.trim()) {
      for (const t of KUBEA_MCP_REMEDIATION_TOOLS) base.add(t);
    }
    if (sysKind === 'schedule' && opts.scheduleNotifyToken?.trim()) {
      for (const t of KUBEA_MCP_NOTIFY_TOOLS) base.add(t);
    }
  }
  return new Set(filterMcpAllowedTools([...base], opts.scope));
}

export function buildTurnAllowedK8sToolSet(scope?: ExecutionScope): Set<string> | null {
  if (!shouldEnableKubernetesMcp(scope) || isScopedRestricted(scope)) return new Set();
  return isUnattendedSystemScope(scope) ? new Set(K8S_MCP_READONLY_TOOLS) : null;
}

export interface McpBridgeDeps {
  createClient?: (name: string) => Client;
  createHttpTransport?: (url: string, headers: Record<string, string>) => Transport;
  createStdioTransport?: (cfg: { command: string; args: string[]; env?: Record<string, string> }) => Transport;
  fetchFn?: typeof fetch;
  now?: () => number;
}

export interface PreparedMcpTurn {
  tools: AgentTool<any>[];
  kubeaToolCount: number;
  k8sToolCount: number;
  close(): Promise<void>;
}

/**
 * H1-compliant + P1-4 pooled MCP Bridge manager:
 * - ZERO cold-start pre-fetch: discovery runs lazily on the first valid turn.
 * - Safely pools stateless HTTP Client/Transport instances per endpoint while injecting per-call
 *   headers (`Authorization`, `X-Kubea-MCP-Scope`, run tokens, `X-Kubea-Tool-Use-Id`, `traceparent`)
 *   strictly via `AsyncLocalStorage` (never stored on shared transport state!).
 * - Physically separates Go MCP (`kubea:*`) and Kubernetes MCP (`k8s:*`) pools so zero KubeZhiwei headers
 *   ever leak to `kubernetes-mcp-server`.
 * - Missing/expired scope ALWAYS fails closed with HTTP 401/403 (zero retry, zero cache pollution)
 *   even when static tool metadata & pooled transport are warm.
 * - Enforces L0 16 KiB output budget on `mcp__kubernetes__*` tool results.
 */
export function createMcpBridgeManager(deps: McpBridgeDeps = {}) {
  const cache = new Map<string, McpToolCacheEntry>();
  const httpPool = new Map<string, PooledHttpClient>();
  const kubeaCallContext = new AsyncLocalStorage<McpCallContext>();
  const k8sCallContext = new AsyncLocalStorage<McpCallContext>();
  const now = deps.now ?? Date.now;
  const baseFetch = deps.fetchFn ?? globalThis.fetch;
  const customTransportOrClient = Boolean(deps.createClient || deps.createHttpTransport);

  const makeClient = deps.createClient ?? ((name: string) => new Client({ name, version: '0.1.0' }));
  const makeHttpTransport = (
    url: string,
    headers: Record<string, string>,
    forwardKubeaHeaders: boolean,
  ): Transport =>
    deps.createHttpTransport
      ? deps.createHttpTransport(url, headers)
      : new StreamableHTTPClientTransport(new URL(url), {
          fetch: buildContextAwareFetch(
            baseFetch,
            () => (forwardKubeaHeaders ? kubeaCallContext.getStore() : k8sCallContext.getStore()),
            forwardKubeaHeaders,
          ),
        });
  const makeStdioTransport =
    deps.createStdioTransport ??
    ((cfg: { command: string; args: string[]; env?: Record<string, string> }) =>
      new StdioClientTransport({
        command: cfg.command,
        args: cfg.args,
        env: cfg.env,
        stderr: 'ignore',
      }));

  async function acquirePooledOrFreshHttp(opts: {
    poolKey: string;
    clientName: string;
    url: string;
    headers: Record<string, string>;
    forwardKubeaHeaders: boolean;
    callStorage: AsyncLocalStorage<McpCallContext>;
    cacheKey: string;
    ttlMs: number;
    traceparent?: string;
    signal?: AbortSignal;
  }): Promise<{ client: Client; defs: McpToolDefinitionMeta[]; release: () => Promise<void> }> {
    const callCtx: McpCallContext = {
      headers: opts.forwardKubeaHeaders ? { ...opts.headers } : {},
      traceparent: opts.traceparent,
    };

    const connectFresh = async (): Promise<{ client: Client; transport: Transport; defs: McpToolDefinitionMeta[] }> => {
      opts.signal?.throwIfAborted();
      const client = makeClient(opts.clientName);
      const transport = makeHttpTransport(opts.url, opts.headers, opts.forwardKubeaHeaders);
      try {
        return await opts.callStorage.run(callCtx, async () => {
          await client.connect(transport, { signal: opts.signal });
          opts.signal?.throwIfAborted();
          const cached = cache.get(opts.cacheKey);
          if (cached && now() - cached.fetchedAt < opts.ttlMs) {
            return { client, transport, defs: cached.defs };
          }
          const resp = await client.listTools(undefined, { signal: opts.signal });
          opts.signal?.throwIfAborted();
          const defs: McpToolDefinitionMeta[] = (resp.tools ?? []).map((t) => ({
            name: t.name,
            description: t.description ?? '',
            inputSchema:
              t.inputSchema && typeof t.inputSchema === 'object'
                ? (t.inputSchema as Record<string, unknown>)
                : { type: 'object', properties: {} },
          }));
          cache.set(opts.cacheKey, { defs, fetchedAt: now() });
          return { client, transport, defs };
        });
      } catch (err) {
        await client.close().catch(() => {});
        throw err;
      }
    };

    if (customTransportOrClient) {
      const fresh = await connectFresh();
      return {
        client: fresh.client,
        defs: fresh.defs,
        release: async () => {
          await fresh.client.close().catch(() => {});
        },
      };
    }

    const existing = httpPool.get(opts.poolKey);
    if (existing) {
      existing.activeRefs += 1;
      existing.lastUsedAt = now();
      try {
        const defs = await opts.callStorage.run(callCtx, async () => {
          opts.signal?.throwIfAborted();
          // H1 fail-closed: ALWAYS validate THIS turn's headers against the server on warm pool!
          await existing.client.ping({ signal: opts.signal });
          opts.signal?.throwIfAborted();
          const cached = cache.get(opts.cacheKey);
          if (cached && now() - cached.fetchedAt < opts.ttlMs) {
            return cached.defs;
          }
          const resp = await existing.client.listTools(undefined, { signal: opts.signal });
          const nextDefs: McpToolDefinitionMeta[] = (resp.tools ?? []).map((t) => ({
            name: t.name,
            description: t.description ?? '',
            inputSchema:
              t.inputSchema && typeof t.inputSchema === 'object'
                ? (t.inputSchema as Record<string, unknown>)
                : { type: 'object', properties: {} },
          }));
          cache.set(opts.cacheKey, { defs: nextDefs, fetchedAt: now() });
          return nextDefs;
        });
        return {
          client: existing.client,
          defs,
          release: async () => {
            existing.activeRefs = Math.max(0, existing.activeRefs - 1);
            existing.lastUsedAt = now();
          },
        };
      } catch (err) {
        existing.activeRefs = Math.max(0, existing.activeRefs - 1);
        const status = extractHttpStatus(err);
        // Never retry on 401/403 or abort!
        if (status === 401 || status === 403 || opts.signal?.aborted) {
          throw err;
        }
        // Evict stale pooled transport on transient transport reset and fall through to fresh connect.
        if (httpPool.get(opts.poolKey) === existing) {
          httpPool.delete(opts.poolKey);
          if (existing.activeRefs === 0) {
            await existing.client.close().catch(() => {});
          }
        }
      }
    }

    const fresh = await connectFresh();
    const pooled: PooledHttpClient = {
      client: fresh.client,
      transport: fresh.transport,
      activeRefs: 1,
      lastUsedAt: now(),
    };
    httpPool.set(opts.poolKey, pooled);
    return {
      client: pooled.client,
      defs: fresh.defs,
      release: async () => {
        pooled.activeRefs = Math.max(0, pooled.activeRefs - 1);
        pooled.lastUsedAt = now();
      },
    };
  }

  function wrapTool(opts: {
    prefixedName: string;
    rawName: string;
    def: McpToolDefinitionMeta;
    getClient: () => Promise<Client>;
    getConfirmedInput?: (toolCallId: string) => Record<string, unknown> | undefined;
    callStorage?: AsyncLocalStorage<McpCallContext>;
    callHeaders?: Record<string, string>;
    traceparent?: string;
    enforceK8sL0Budget?: {
      maxBytes: number;
      archive?: McpBridgeTurnOptions['archiveK8sOutput'];
    };
  }): AgentTool<any> {
    return {
      name: opts.prefixedName,
      label: opts.rawName,
      description: opts.def.description,
      parameters: unsafe(opts.def.inputSchema),
      execute: async (toolCallId, params, signal): Promise<AgentToolResult<unknown>> => {
        if (signal?.aborted) {
          return { content: [{ type: 'text', text: 'Operation aborted' }], details: undefined, isError: true };
        }
        const confirmed = opts.getConfirmedInput?.(toolCallId);
        const args = (confirmed ?? params ?? {}) as Record<string, unknown>;
        const runCall = async () => {
          const client = await opts.getClient();
          return client.callTool(
            { name: opts.rawName, arguments: args },
            undefined,
            // The Go exporter can stream for 3 minutes before it finalizes the archive.
            opts.prefixedName === 'mcp__kubea__export_logs' ? { signal, timeout: 195_000 } : { signal },
          );
        };
        try {
          const res = opts.callStorage
            ? await opts.callStorage.run(
                {
                  headers: opts.callHeaders ? { ...opts.callHeaders } : {},
                  toolCallId: toolCallId || undefined,
                  traceparent: opts.traceparent,
                },
                runCall,
              )
            : await runCall();
          const formatted = formatMcpResultText(res);
          let finalText = formatted.text;
          if (opts.enforceK8sL0Budget) {
            const maxBytes = Math.max(1024, opts.enforceK8sL0Budget.maxBytes);
            if (Buffer.byteLength(finalText, 'utf8') > maxBytes) {
              const preview = compressOutputL0(finalText, { maxBytes });
              let refId: string | undefined;
              let archivedBytes: number | undefined;
              let archiveFailed = false;
              if (opts.enforceK8sL0Budget.archive) {
                const ar: { ok: boolean; refId?: string; archivedBytes?: number } =
                  await opts.enforceK8sL0Budget
                    .archive(opts.prefixedName, finalText, preview.sourceTruncated)
                    .catch(() => ({ ok: false }));
                if (ar.ok && ar.refId) {
                  refId = ar.refId;
                  archivedBytes = ar.archivedBytes;
                } else {
                  archiveFailed = true;
                }
              }
              finalText = compressOutputL0(finalText, {
                maxBytes,
                sourceTruncated: preview.sourceTruncated,
                refId,
                archivedBytes,
                archiveFailed,
              }).text;
            }
          }
          return {
            content: [{ type: 'text', text: finalText }],
            details: undefined,
            ...(formatted.isError ? { isError: true } : {}),
          };
        } catch (err) {
          const status = extractHttpStatus(err);
          const msg = err instanceof Error ? err.message : String(err);
          const prefix = status === 403 ? 'ERROR: MCP HTTP 403 forbidden: ' : 'ERROR: ';
          return {
            content: [{ type: 'text', text: msg.startsWith('ERROR:') ? msg : `${prefix}${msg}` }],
            details: status ? { status } : undefined,
            isError: true,
          };
        }
      },
    };
  }

  async function prepareTurn(opts: McpBridgeTurnOptions): Promise<PreparedMcpTurn> {
    const ttlMs = opts.cacheTtlMs ?? DEFAULT_MCP_CACHE_TTL_MS;
    const releasers: Array<() => Promise<void>> = [];
    const close = async () => {
      await Promise.allSettled(releasers.map((fn) => fn()));
      releasers.length = 0;
    };

    // 1. Go MCP transport (pooled per endpoint, per-call isolated headers via AsyncLocalStorage)
    const kubeaHeaders = { ...opts.kubeaMcpHeaders };
    const kubeaCacheKey = `kubea:${opts.kubeaMcpUrl}`;

    let kubeaClient: Client;
    let kubeaDefs: McpToolDefinitionMeta[];
    try {
      const acquired = await acquirePooledOrFreshHttp({
        poolKey: kubeaCacheKey,
        clientName: 'kubea-pi-kubea-mcp',
        url: opts.kubeaMcpUrl,
        headers: kubeaHeaders,
        forwardKubeaHeaders: true,
        callStorage: kubeaCallContext,
        cacheKey: kubeaCacheKey,
        ttlMs,
        traceparent: opts.traceparent,
        signal: opts.signal,
      });
      kubeaClient = acquired.client;
      kubeaDefs = acquired.defs;
      releasers.push(acquired.release);
    } catch (err) {
      await close();
      const status = extractHttpStatus(err);
      if (status === 403 || status === 401) {
        throw new McpHttpAuthError(status, err instanceof Error ? err.message : `MCP HTTP ${status} forbidden`);
      }
      throw err;
    }

    const allowedKubea = buildTurnAllowedKubeaToolSet({
      scope: opts.scope,
      remediationRunToken: opts.remediationRunToken,
      scheduleNotifyToken: opts.scheduleNotifyToken,
    });

    const tools: AgentTool<any>[] = [];
    let kubeaToolCount = 0;
    for (const def of kubeaDefs) {
      const prefixed = `mcp__kubea__${def.name}`;
      if (!allowedKubea.has(prefixed)) continue;
      tools.push(
        wrapTool({
          prefixedName: prefixed,
          rawName: def.name,
          def,
          getClient: async () => kubeaClient,
          getConfirmedInput: opts.getConfirmedInput,
          callStorage: kubeaCallContext,
          callHeaders: kubeaHeaders,
          traceparent: opts.traceparent,
        }),
      );
      kubeaToolCount++;
    }

    // 2. Kubernetes MCP transport (physically separate pool & context — ZERO KubeZhiwei headers ever sent!)
    let k8sToolCount = 0;
    if (opts.k8sMcp && shouldEnableKubernetesMcp(opts.scope)) {
      const k8sCfg = opts.k8sMcp;
      const k8sMaxBytes = opts.k8sOutputMaxBytes ?? DEFAULT_L0_MAX_BYTES;
      const k8sCacheKey =
        k8sCfg.type === 'http'
          ? `k8s:http:${k8sCfg.url ?? ''}`
          : `k8s:stdio:${k8sCfg.command ?? ''}:${(k8sCfg.args ?? []).join(' ')}`;

      try {
        let k8sClient: Client;
        let k8sDefs: McpToolDefinitionMeta[];
        if (k8sCfg.type === 'http') {
          const acquired = await acquirePooledOrFreshHttp({
            poolKey: k8sCacheKey,
            clientName: 'kubea-pi-k8s-mcp',
            url: k8sCfg.url!,
            headers: {},
            forwardKubeaHeaders: false,
            callStorage: k8sCallContext,
            cacheKey: k8sCacheKey,
            ttlMs,
            traceparent: opts.traceparent,
            signal: opts.signal,
          });
          k8sClient = acquired.client;
          k8sDefs = acquired.defs;
          releasers.push(acquired.release);
        } else {
          const client = makeClient('kubea-pi-k8s-mcp');
          const transport = makeStdioTransport({
            command: k8sCfg.command!,
            args: k8sCfg.args ?? [],
            env: k8sCfg.env,
          });
          await client.connect(transport, { signal: opts.signal });
          opts.signal?.throwIfAborted();
          const cached = cache.get(k8sCacheKey);
          if (cached && now() - cached.fetchedAt < ttlMs) {
            k8sDefs = cached.defs;
          } else {
            const resp = await client.listTools(undefined, { signal: opts.signal });
            k8sDefs = (resp.tools ?? []).map((t) => ({
              name: t.name,
              description: t.description ?? '',
              inputSchema:
                t.inputSchema && typeof t.inputSchema === 'object'
                  ? (t.inputSchema as Record<string, unknown>)
                  : { type: 'object', properties: {} },
            }));
            cache.set(k8sCacheKey, { defs: k8sDefs, fetchedAt: now() });
          }
          k8sClient = client;
          releasers.push(async () => {
            await client.close().catch(() => {});
          });
        }

        const allowFilter = buildTurnAllowedK8sToolSet(opts.scope);
        for (const def of k8sDefs) {
          const prefixed = `mcp__kubernetes__${def.name}`;
          if (allowFilter && !allowFilter.has(prefixed)) continue;
          tools.push(
            wrapTool({
              prefixedName: prefixed,
              rawName: def.name,
              def,
              getClient: async () => k8sClient,
              getConfirmedInput: opts.getConfirmedInput,
              callStorage: k8sCfg.type === 'http' ? k8sCallContext : undefined,
              callHeaders: {},
              traceparent: opts.traceparent,
              enforceK8sL0Budget: {
                maxBytes: k8sMaxBytes,
                archive: opts.archiveK8sOutput,
              },
            }),
          );
          k8sToolCount++;
        }
      } catch (err) {
        if (opts.signal?.aborted) {
          await close();
          opts.signal.throwIfAborted();
        }
        console.warn(
          '[pi-mcp] kubernetes MCP discovery failed (continuing with kubea MCP only):',
          err instanceof Error ? err.message : String(err),
        );
      }
    }

    return { tools, kubeaToolCount, k8sToolCount, close };
  }

  return {
    prepareTurn,
    clearCache: () => cache.clear(),
    cachedEntryCount: () => cache.size,
    pooledClientCount: () => httpPool.size,
    async closePool(): Promise<void> {
      const entries = [...httpPool.values()];
      httpPool.clear();
      await Promise.allSettled(entries.map((e) => e.client.close()));
    },
  };
}
