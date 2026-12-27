import type { PluginManifest } from '../../extensions/api.ts';

export const CONTEXT_MANAGER_MANIFEST: PluginManifest = {
  id: 'context-manager',
  version: '1.0.0',
  apiVersion: 1,
  description: 'L1 cache-aware dynamic pruning with prune_decision telemetry and L2 deterministic compaction fallback.',
  capabilities: ['context.transform', 'context.compact', 'storage.archive', 'events.emit'],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      protect_recent_steps: { type: 'number', default: 3, description: 'Number of most recent steps protected from L1 pruning' },
      min_prune_chars: { type: 'number', default: 1200, description: 'Minimum character length of old readonly tool results considered for L1 pruning' },
      overflow_ratio: { type: 'number', default: 0.7, description: 'Context usage ratio at which overflow protection forces pruning' },
      expected_remaining_turns: { type: 'number', default: 3, description: 'Horizon turns used for cache-rebuild cost-benefit calculation' },
    },
    additionalProperties: false,
  },
  enabledByDefault: true,
};
