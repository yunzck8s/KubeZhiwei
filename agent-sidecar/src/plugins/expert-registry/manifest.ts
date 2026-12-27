import type { PluginManifest } from '../../extensions/api.ts';

export const EXPERT_REGISTRY_MANIFEST: PluginManifest = {
  id: 'expert-registry',
  version: '1.0.0',
  apiVersion: 1,
  description:
    'Declarative read-only specialist registry (5 built-ins + admin .md definitions), DAG orchestrator, managed whiteboard, and cross-protocol fallback.',
  capabilities: ['events.emit', 'storage.archive', 'storage.recall', 'storage.state', 'budget.read'],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      experts_dir: {
        type: 'string',
        description: 'Optional admin-configured declarative specialist directory (must stay outside user workspace)',
      },
      max_dag_nodes: {
        type: 'number',
        description: 'Maximum nodes permitted in a single DAG batch (capped at 8)',
        default: 8,
      },
      max_concurrent_experts: {
        type: 'number',
        description: 'Maximum concurrently running specialists per turn (Go catalog key, default 3)',
        default: 3,
      },
      default_timeout_ms: {
        type: 'number',
        description: 'Default subagent queue wait timeout in milliseconds (Go catalog key, default 60000)',
        default: 60_000,
      },
      task_timeout_ms: {
        type: 'number',
        description: 'Default single subagent task execution timeout in milliseconds (default 150000)',
        default: 150_000,
      },
      max_concurrent: {
        type: 'number',
        description: 'Alias for max_concurrent_experts (default 3)',
        default: 3,
      },
      resume_ttl_ms: {
        type: 'number',
        description: 'Subagent transcript resume TTL in milliseconds (default 3600000)',
        default: 3_600_000,
      },
    },
    additionalProperties: false,
  },
  enabledByDefault: true,
};
