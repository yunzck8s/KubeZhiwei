import type { PluginManifest } from '../../extensions/api.ts';

export const EXTERNAL_MCP_PLUGIN_ID = 'external-mcp';
export const EXTERNAL_MCP_TOOL_PREFIX = 'mcp__ext__';

export const DEFAULT_EXTERNAL_MCP_MAX_SERVERS = 16;
export const DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC = 600;
export const DEFAULT_EXTERNAL_MCP_CATALOG_TIMEOUT_MS = 5_000;
export const DEFAULT_EXTERNAL_MCP_INVOKE_TIMEOUT_MS = 30_000;
export const DEFAULT_EXTERNAL_MCP_MAX_OUTPUT_BYTES = 16_384;

export const EXTERNAL_MCP_MANIFEST: PluginManifest = {
  id: EXTERNAL_MCP_PLUGIN_ID,
  version: '1.0.0',
  apiVersion: 1,
  description:
    'Managed external MCP server integration via Go SSRF outbound gateway with direct_tools_mode discovery, idle connection reaping, L0 16 KiB source-tagged truncation, and fail-closed single-approval governance.',
  capabilities: ['tools.register', 'tools.discover', 'events.emit', 'storage.archive', 'budget.read'],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      max_servers: {
        type: 'number',
        default: DEFAULT_EXTERNAL_MCP_MAX_SERVERS,
        description: 'Go allowlisted maximum external MCP servers loaded per turn',
      },
      max_invoke_timeout_ms: {
        type: 'number',
        default: DEFAULT_EXTERNAL_MCP_INVOKE_TIMEOUT_MS,
        description: 'Go allowlisted per-tool invocation timeout cap in ms (<= 30000)',
      },
      default_direct_tools_mode: {
        type: 'string',
        enum: ['search', 'false', 'allowlist', 'true'],
        default: 'search',
        description: 'Go allowlisted fallback direct_tools_mode when omitted by a server entry',
      },
      idle_timeout_sec: {
        type: 'number',
        default: DEFAULT_EXTERNAL_MCP_IDLE_TIMEOUT_SEC,
        description: 'Default idle reaping TTL in seconds for pooled external MCP handles (default 600s)',
      },
      catalog_timeout_ms: {
        type: 'number',
        default: DEFAULT_EXTERNAL_MCP_CATALOG_TIMEOUT_MS,
        description: 'Timeout in ms when loading authorized external MCP server catalog from Go BFF',
      },
      invoke_timeout_ms: {
        type: 'number',
        default: DEFAULT_EXTERNAL_MCP_INVOKE_TIMEOUT_MS,
        description: 'Per-tool invocation timeout in ms routed through Go outbound gateway (<= 30000)',
      },
      max_output_bytes: {
        type: 'number',
        default: DEFAULT_EXTERNAL_MCP_MAX_OUTPUT_BYTES,
        description: 'L0 bounded output cap for external MCP responses (<= 16384 bytes)',
      },
    },
    additionalProperties: false,
  },
  enabledByDefault: false,
};
