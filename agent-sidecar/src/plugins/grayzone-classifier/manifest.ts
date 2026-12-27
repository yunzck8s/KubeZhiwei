import type { PluginManifest } from '../../extensions/api.ts';

export const GRAYZONE_CLASSIFIER_MANIFEST: PluginManifest = {
  id: 'grayzone-classifier',
  version: '1.0.0',
  apiVersion: 1,
  description:
    'Optional subModel gray-zone classifier for AST-unknown / Tier 2 Bash and mcp__kubea__host_exec commands in interactive mode (disabled by default; monotonic: may only confirm ask with explanation or escalate to deny; fails closed to ask on timeout/error).',
  capabilities: ['events.emit', 'telemetry.record', 'budget.read'],
  sessionKinds: ['chat'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      timeout_ms: {
        type: 'number',
        description: 'Strict AbortSignal timeout in milliseconds (default and max 4000)',
        default: 4000,
      },
      confidence_threshold: {
        type: 'number',
        description: 'Classifier confidence threshold (Go catalog key, default 0.7)',
        default: 0.7,
      },
    },
    additionalProperties: false,
  },
  enabledByDefault: false,
};
