import type { PluginManifest } from '../../extensions/api.ts';

export const EVIDENCE_VERIFIER_MANIFEST: PluginManifest = {
  id: 'evidence-verifier',
  version: '1.0.0',
  apiVersion: 1,
  description:
    'Clean-context read-only evidence verification pass and mandatory submission gate before external notifications, plan exit, reports, or L2 remediation.',
  capabilities: ['events.emit', 'storage.state', 'telemetry.record', 'budget.read'],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      mandatory_gate: {
        type: 'boolean',
        description: 'Block external notification, ExitPlanMode, report delivery, or L2 remediation when verification does not pass',
        default: false,
      },
      mandatory: {
        type: 'boolean',
        description: 'Alias for mandatory_gate (Go catalog key)',
        default: false,
      },
      require_refs: {
        type: 'boolean',
        description: 'Require at least one structured evidence ref or read-only tool result (Go catalog key)',
        default: false,
      },
      max_revisions: {
        type: 'number',
        description: 'Maximum revision passes returned to main agent before holding draft (capped at 1)',
        default: 1,
      },
      timeout_ms: {
        type: 'number',
        description: 'Timeout in ms for clean-context verification pass (default 15000)',
        default: 15_000,
      },
    },
    additionalProperties: false,
  },
  enabledByDefault: true,
};
