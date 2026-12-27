import type { PluginManifest } from '../../extensions/api.ts';

export const TOOL_SEARCH_MANIFEST: PluginManifest = {
  id: 'tool-search',
  version: '1.0.0',
  apiVersion: 1,
  description: 'Dynamic Core/Deferred tool catalog with on-demand ToolSearch discovery and Pi 1.10.0 prepareNextTurnWithContext schema declaration.',
  capabilities: ['tools.register', 'tools.discover', 'events.emit'],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      max_search_results: { type: 'number', default: 6, description: 'Maximum deferred tools unlocked per ToolSearch call (Go allowlisted key)' },
      core_tool_limit: { type: 'number', default: 20, description: 'Maximum Core tools declared in initialState.tools (Go allowlisted key)' },
      max_results: { type: 'number', default: 6, description: 'Alias for max_search_results' },
      max_index_chars: { type: 'number', default: 1800, description: 'Character cap for compact deferred catalog index (~300-500 tokens)' },
    },
    additionalProperties: false,
  },
  enabledByDefault: false,
};
