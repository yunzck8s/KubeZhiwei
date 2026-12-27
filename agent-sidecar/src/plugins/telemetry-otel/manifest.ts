import type { PluginManifest } from '../../extensions/api.ts';

export const TELEMETRY_OTEL_MANIFEST: PluginManifest = {
  id: 'telemetry-otel',
  version: '1.0.0',
  apiVersion: 1,
  description: 'W3C traceparent propagation, scrubbed span recording (@earendil-works/pi-telemetry), and optional bounded OTLP/HTTP JSON export.',
  capabilities: ['events.subscribe', 'telemetry.record'],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      endpoint: { type: 'string', default: '', description: 'OTLP/HTTP traces URL (Go allowlisted key)' },
      otlp_endpoint: { type: 'string', default: '', description: 'Alias for OTLP/HTTP traces URL' },
      export_enabled: { type: 'boolean', default: false, description: 'Explicit OTLP export toggle (default off)' },
      service_name: { type: 'string', default: 'kubea-agent-sidecar', description: 'OTel service.name resource attribute' },
      sample_rate: { type: 'number', default: 1, description: 'Trace export sample rate [0, 1]' },
      batch_size: { type: 'number', default: 32, description: 'OTLP export batch size' },
      max_queue_size: { type: 'number', default: 256, description: 'Bounded span queue size' },
      flush_interval_ms: { type: 'number', default: 2000, description: 'Background batch flush interval in ms' },
      timeout_ms: { type: 'number', default: 3000, description: 'HTTP export timeout in ms' },
    },
    additionalProperties: false,
  },
  enabledByDefault: false,
};
