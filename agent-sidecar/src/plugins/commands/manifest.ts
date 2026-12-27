import type { PluginManifest } from '../../extensions/api.ts';

export const COMMANDS_MANIFEST: PluginManifest = {
  id: 'commands',
  version: '1.0.0',
  apiVersion: 1,
  description: 'Built-in P1 explicit slash commands (/context, /cost, /tools, /compact) scoped to current session permissions.',
  capabilities: ['commands.register', 'budget.read'],
  sessionKinds: ['chat'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {},
    additionalProperties: false,
  },
  enabledByDefault: true,
};
