import type { PluginManifest } from '../../extensions/api.ts';

export const WEB_ACCESS_PLUGIN_ID = 'web-access';
export const WEB_ACCESS_TOOL_NAME = 'web_fetch_readonly';

export const DEFAULT_WEB_ACCESS_TIMEOUT_MS = 10_000;
export const DEFAULT_WEB_ACCESS_MAX_BYTES = 65_536;

export const WEB_ACCESS_MANIFEST: PluginManifest = {
  id: WEB_ACCESS_PLUGIN_ID,
  version: '1.0.0',
  apiVersion: 1,
  description:
    'Opt-in read-only web fetch routed exclusively through Go outbound SSRF & domain-allowlist gateway (default disabled; zero direct outbound HTTP from Sidecar).',
  capabilities: ['tools.register', 'events.emit', 'budget.read'],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      allowed_domains: {
        description: 'Go-governed exact domain allowlist (enforced fail-closed by Go outbound gateway)',
      },
      timeout_ms: {
        type: 'number',
        default: DEFAULT_WEB_ACCESS_TIMEOUT_MS,
        description: 'Gateway request timeout in milliseconds (<= 30000)',
      },
      max_bytes: {
        type: 'number',
        default: DEFAULT_WEB_ACCESS_MAX_BYTES,
        description: 'Maximum sanitized response bytes returned (<= 65536)',
      },
    },
    additionalProperties: false,
  },
  enabledByDefault: false,
};
