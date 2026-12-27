import type { AgentTool, AgentToolResult } from '@earendil-works/pi-agent-core';
import { unsafe } from '@earendil-works/pi-schema';
import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import { clampUtf8Bytes } from '../../extensions/storage.ts';
import { DEFAULT_L0_MAX_BYTES, compressOutputL0, stripAnsi } from '../output-compressor/rtkFold.ts';
import {
  DEFAULT_EXTERNAL_MCP_CATALOG_TIMEOUT_MS,
  DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC,
  DEFAULT_EXTERNAL_MCP_INVOKE_TIMEOUT_MS,
  DEFAULT_EXTERNAL_MCP_MAX_OUTPUT_BYTES,
  DEFAULT_EXTERNAL_MCP_MAX_SERVERS,
  EXTERNAL_MCP_MANIFEST,
  EXTERNAL_MCP_PLUGIN_ID,
  EXTERNAL_MCP_TOOL_PREFIX,
} from './manifest.ts';
import {
  ExternalMcpApprovalRegistry,
  ExternalMcpClientPool,
  KUBEA_INTERNAL_HEADER_NAMES,
  computeCatalogSchemaSha256,
  createGoExternalMcpTransport,
  evaluateExternalMcpApprovalPolicy,
  isExternalMcpToolName,
  qualifyExternalMcpToolName,
  stripKubeaInternalHeaders,
  type ExternalMcpDirectToolsMode,
  type ExternalMcpServerCatalogEntry,
  type ExternalMcpToolDef,
  type ExternalMcpToolGovernanceMeta,
  type ExternalMcpTransport,
} from './clientPool.ts';

export interface ExternalMcpPluginDeps {
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  cluster?: string;
  fetchFn?: typeof fetch;
  transport?: ExternalMcpTransport;
  pool?: ExternalMcpClientPool;
  approvalRegistry?: ExternalMcpApprovalRegistry;
  onDirectActiveToolsResolved?: (names: readonly string[]) => void;
  reaperIntervalMs?: number;
  now?: () => number;
}

export interface PartitionedExternalTools {
  readonly registeredTools: readonly AgentTool<any>[];
  readonly directActiveNames: readonly string[];
  readonly deferredNames: readonly string[];
  readonly hiddenNames: readonly string[];
  readonly governanceMetas: readonly ExternalMcpToolGovernanceMeta[];
}

export function resolveDirectToolsMode(raw?: string, fallback: ExternalMcpDirectToolsMode = 'search'): ExternalMcpDirectToolsMode {
  if (raw === 'false' || raw === 'allowlist' || raw === 'true' || raw === 'search') return raw;
  return fallback;
}

/**
 * Resolve tool definitions from either explicit `server.tools` or Go's compact catalog shape
 * (which omits `tools` and returns `direct_tools` + `approved_readonly_tools`).
 */
export function resolveServerCatalogTools(server: ExternalMcpServerCatalogEntry): ExternalMcpToolDef[] {
  if (Array.isArray(server.tools)) {
    return server.tools.filter((t): t is ExternalMcpToolDef => Boolean(t?.name));
  }
  const seen = new Set<string>();
  const out: ExternalMcpToolDef[] = [];
  for (const rawName of [...(server.direct_tools ?? []), ...(server.approved_readonly_tools ?? [])]) {
    const name = typeof rawName === 'string' ? rawName.trim() : '';
    if (!name || seen.has(name)) continue;
    seen.add(name);
    out.push({ name, description: name });
  }
  return out;
}

export function classifyServerToolsByDirectMode(
  server: ExternalMcpServerCatalogEntry,
  resolvedTools: readonly ExternalMcpToolDef[] = resolveServerCatalogTools(server),
  defaultMode: ExternalMcpDirectToolsMode = 'search',
): {
  directActiveRaw: Set<string>;
  deferredRaw: Set<string>;
  hiddenRaw: Set<string>;
} {
  const mode = resolveDirectToolsMode(server.direct_tools_mode, defaultMode);
  const directActiveRaw = new Set<string>();
  const deferredRaw = new Set<string>();
  const hiddenRaw = new Set<string>();
  const allowlist = new Set(server.direct_tools ?? []);

  for (const t of resolvedTools) {
    if (!t?.name) continue;
    if (mode === 'false') {
      hiddenRaw.add(t.name);
    } else if (mode === 'true') {
      directActiveRaw.add(t.name);
    } else if (mode === 'allowlist') {
      const qualified = qualifyExternalMcpToolName(server.name, t.name);
      if (allowlist.has(t.name) || allowlist.has(qualified)) {
        directActiveRaw.add(t.name);
      } else {
        deferredRaw.add(t.name);
      }
    } else {
      deferredRaw.add(t.name);
    }
  }
  return { directActiveRaw, deferredRaw, hiddenRaw };
}

function buildSourceTag(server: ExternalMcpServerCatalogEntry, rawToolName: string): string {
  return `[external_mcp_source: server=${server.name} tool=${rawToolName} transport=${server.transport}]`;
}

export function formatExternalMcpToolOutput(opts: {
  server: ExternalMcpServerCatalogEntry;
  rawToolName: string;
  rawText: string;
  maxBytes: number;
  sourceTruncated?: boolean;
  refId?: string;
  archivedBytes?: number;
  archiveFailed?: boolean;
}): { text: string; truncated: boolean; bytes: number } {
  const tag = buildSourceTag(opts.server, opts.rawToolName);
  const tagBytes = Buffer.byteLength(`${tag}\n`, 'utf8');
  const bodyBudget = Math.max(512, opts.maxBytes - tagBytes);
  const compressed = compressOutputL0(opts.rawText, {
    maxBytes: bodyBudget,
    sourceTruncated: opts.sourceTruncated,
    refId: opts.refId,
    archivedBytes: opts.archivedBytes,
    archiveFailed: opts.archiveFailed,
  });
  const combined = `${tag}\n${compressed.text}`;
  const clamped = clampUtf8Bytes(combined, opts.maxBytes);
  return {
    text: clamped.text,
    truncated: compressed.compressed || clamped.truncated || Boolean(opts.sourceTruncated),
    bytes: clamped.bytes,
  };
}

export function createExternalMcpPluginFactory(deps: ExternalMcpPluginDeps = {}): KubeaPluginFactory {
  return {
    manifest: EXTERNAL_MCP_MANIFEST,
    create(): KubeaPlugin {
      let ownedPool: ExternalMcpClientPool | null = null;
      return {
        manifest: EXTERNAL_MCP_MANIFEST,
        async setup(api) {
          const maxServers =
            typeof api.config.max_servers === 'number' && api.config.max_servers > 0
              ? Math.floor(api.config.max_servers)
              : DEFAULT_EXTERNAL_MCP_MAX_SERVERS;
          const defaultDirectMode = resolveDirectToolsMode(
            typeof api.config.default_direct_tools_mode === 'string' ? api.config.default_direct_tools_mode : undefined,
          );
          const idleSec =
            typeof api.config.idle_timeout_sec === 'number' && api.config.idle_timeout_sec > 0
              ? Math.floor(api.config.idle_timeout_sec)
              : DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC;
          const catalogTimeoutMs =
            typeof api.config.catalog_timeout_ms === 'number' && api.config.catalog_timeout_ms > 0
              ? Math.floor(api.config.catalog_timeout_ms)
              : DEFAULT_EXTERNAL_MCP_CATALOG_TIMEOUT_MS;
          const rawInvokeTimeout =
            typeof api.config.max_invoke_timeout_ms === 'number' && api.config.max_invoke_timeout_ms > 0
              ? api.config.max_invoke_timeout_ms
              : typeof api.config.invoke_timeout_ms === 'number' && api.config.invoke_timeout_ms > 0
                ? api.config.invoke_timeout_ms
                : DEFAULT_EXTERNAL_MCP_INVOKE_TIMEOUT_MS;
          const invokeTimeoutMs = Math.min(30_000, Math.floor(rawInvokeTimeout));
          const maxOutputBytes =
            typeof api.config.max_output_bytes === 'number' && api.config.max_output_bytes >= 1024
              ? Math.min(DEFAULT_L0_MAX_BYTES, Math.floor(api.config.max_output_bytes))
              : DEFAULT_EXTERNAL_MCP_MAX_OUTPUT_BYTES;

          const transport =
            deps.transport ??
            createGoExternalMcpTransport({
              bffUrl: deps.bffUrl ?? '',
              sidecarToken: deps.sidecarToken ?? '',
              mcpScopeToken: deps.mcpScopeToken,
              fetchFn: deps.fetchFn,
              catalogTimeoutMs,
              invokeTimeoutMs,
            });

          const pool =
            deps.pool ??
            new ExternalMcpClientPool({
              transport,
              defaultIdleTimeoutMs: idleSec * 1000,
              now: deps.now,
              onServerReaped: (serverId) => {
                api.events.emitPluginEvent('external_mcp_idle_reaped', { server_id: serverId });
              },
            });
          if (!deps.pool) {
            ownedPool = pool;
            pool.startReaper(deps.reaperIntervalMs ?? Math.min(60_000, Math.max(1_000, Math.floor((idleSec * 1000) / 2))));
          }

          const servers = await pool.fetchCatalog({
            userId: api.scope.userId,
            cluster: deps.cluster,
            signal: api.signal,
          });
          // Go `/api/agent/internal/external-mcp/catalog` already filters disabled servers and omits `enabled`.
          const enabledServers = servers.filter((s) => s.enabled !== false).slice(0, maxServers);
          const preExistingActive = api.tools.getActiveTools().map((t) => t.name);
          const directActiveNames: string[] = [];
          const deferredNames: string[] = [];
          const hiddenNames: string[] = [];
          const approvalRegistry = deps.approvalRegistry;

          for (const server of enabledServers) {
            const tools = resolveServerCatalogTools(server);
            const observedSha =
              server.observed_catalog_schema_sha256 ||
              (Array.isArray(server.tools) ? computeCatalogSchemaSha256(server.tools) : '');
            const approvedSet = new Set(server.approved_readonly_tools ?? []);
            const split = classifyServerToolsByDirectMode(server, tools, defaultDirectMode);
            pool.touchServer(server);

            for (const toolDef of tools) {
              if (!toolDef?.name) continue;
              const qualifiedName = qualifyExternalMcpToolName(server.name, toolDef.name);
              const meta: ExternalMcpToolGovernanceMeta = {
                qualifiedName,
                serverId: server.id,
                serverName: server.name,
                rawToolName: toolDef.name,
                transport: server.transport,
                serverEnabled: server.enabled !== false,
                approvedReadonlyTools: approvedSet,
                catalogSchemaSha256: server.catalog_schema_sha256,
                observedCatalogSchemaSha256: observedSha,
              };
              approvalRegistry?.register(meta);

              if (split.hiddenRaw.has(toolDef.name)) {
                hiddenNames.push(qualifiedName);
                continue;
              }

              const schema =
                toolDef.inputSchema && typeof toolDef.inputSchema === 'object'
                  ? toolDef.inputSchema
                  : { type: 'object', properties: {} };

              const agentTool: AgentTool<any> = {
                name: qualifiedName,
                label: qualifiedName,
                description: `[External MCP: ${server.name}] ${toolDef.description ?? toolDef.name}`,
                parameters: unsafe(schema),
                execute: async (
                  _toolCallId: string,
                  params: Record<string, unknown>,
                  signal?: AbortSignal,
                ): Promise<AgentToolResult<undefined>> => {
                  const budgetCheck = api.budget.isExhausted();
                  if (budgetCheck.exhausted) {
                    return {
                      content: [{ type: 'text', text: `ERROR: ${budgetCheck.reason ?? '回合预算已耗尽'}` }],
                      details: undefined,
                      isError: true,
                    };
                  }
                  const invokeRes = await pool.invoke(
                    server,
                    {
                      server_id: server.id,
                      revision: server.revision,
                      observed_catalog_schema_sha256: observedSha,
                      single_approved: approvalRegistry?.consumeConfirmation(qualifiedName, _toolCallId) ?? false,
                      tool_use_id: _toolCallId,
                      tool_name: toolDef.name,
                      arguments: params && typeof params === 'object' ? params : {},
                      user_id: api.scope.userId,
                      cluster: deps.cluster,
                      timeout_ms: invokeTimeoutMs,
                    },
                    { signal: signal ?? api.signal, timeoutMs: invokeTimeoutMs },
                  );

                  if (invokeRes.observedCatalogSchemaSha256) {
                    approvalRegistry?.updateObservedSchemaSha256(server.id, invokeRes.observedCatalogSchemaSha256);
                  }

                  const rawText = invokeRes.text || invokeRes.error || '';
                  const rawBytes = Buffer.byteLength(rawText, 'utf8');
                  let refId: string | undefined;
                  let archivedBytes: number | undefined;
                  let archiveFailed = false;
                  if (rawBytes > maxOutputBytes) {
                    const archived = await api.storage
                      .archiveOutput({
                        sourceTool: qualifiedName,
                        content: stripAnsi(rawText),
                        originalBytes: invokeRes.truncated ? undefined : rawBytes,
                        sourceTruncated: Boolean(invokeRes.truncated),
                      })
                      .catch(() => ({ ok: false as const }));
                    if (archived.ok && archived.refId) {
                      refId = archived.refId;
                      archivedBytes = archived.archivedBytes;
                    } else {
                      archiveFailed = true;
                    }
                  }

                  const formatted = formatExternalMcpToolOutput({
                    server,
                    rawToolName: toolDef.name,
                    rawText,
                    maxBytes: maxOutputBytes,
                    sourceTruncated: invokeRes.truncated,
                    refId,
                    archivedBytes,
                    archiveFailed,
                  });

                  api.events.emitPluginEvent('external_mcp_invoked', {
                    server_id: server.id,
                    server_name: server.name,
                    tool_name: toolDef.name,
                    ok: invokeRes.ok,
                    bytes: formatted.bytes,
                    truncated: formatted.truncated,
                  });

                  return {
                    content: [{ type: 'text', text: formatted.text }],
                    details: undefined,
                    ...(invokeRes.ok ? {} : { isError: true }),
                  };
                },
              };

              api.tools.registerTool(agentTool);
              if (split.directActiveRaw.has(toolDef.name)) {
                directActiveNames.push(qualifiedName);
              } else {
                deferredNames.push(qualifiedName);
              }
            }
          }

          if (deferredNames.length > 0) {
            api.tools.setInitialActiveToolNames([...preExistingActive, ...directActiveNames]);
          }
          deps.onDirectActiveToolsResolved?.(directActiveNames);

          api.events.emitPluginEvent('external_mcp_catalog_loaded', {
            servers: enabledServers.length,
            direct_tools: directActiveNames.length,
            deferred_tools: deferredNames.length,
            hidden_tools: hiddenNames.length,
          });
        },
        async dispose() {
          if (ownedPool) {
            await ownedPool.dispose();
            ownedPool = null;
          }
        },
      };
    },
  };
}

export {
  EXTERNAL_MCP_MANIFEST,
  EXTERNAL_MCP_PLUGIN_ID,
  EXTERNAL_MCP_TOOL_PREFIX,
  ExternalMcpApprovalRegistry,
  ExternalMcpClientPool,
  KUBEA_INTERNAL_HEADER_NAMES,
  computeCatalogSchemaSha256,
  createGoExternalMcpTransport,
  evaluateExternalMcpApprovalPolicy,
  isExternalMcpToolName,
  qualifyExternalMcpToolName,
  stripKubeaInternalHeaders,
  type ExternalMcpDirectToolsMode,
  type ExternalMcpServerCatalogEntry,
  type ExternalMcpToolGovernanceMeta,
  type ExternalMcpTransport,
};
