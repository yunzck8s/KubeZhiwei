import type { PluginManifest } from '../../extensions/api.ts';

export const OUTPUT_COMPRESSOR_MANIFEST: PluginManifest = {
  id: 'output-compressor',
  version: '1.0.0',
  apiVersion: 1,
  description: 'L0 log/output folding (ANSI strip, repeat fold, grep grouping, 16 KiB cap), managed out-of-workspace archiving, and bounded recall_archived_output.',
  capabilities: [
    'tools.register',
    'tool.output.transform',
    'storage.archive',
    'storage.recall',
    'events.emit',
  ],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      max_inline_bytes: { type: 'number', default: 16384, description: 'L0 safe view UTF-8 byte cap (Go allowlisted key, default 16 KiB)' },
      fold_repeats: { type: 'boolean', default: true, description: 'Enable repeated-line folding (Go allowlisted key)' },
      max_output_bytes: { type: 'number', default: 16384, description: 'Alias for max_inline_bytes' },
      min_compress_bytes: { type: 'number', default: 4096, description: 'Minimum bytes before applying full folding/archiving' },
    },
    additionalProperties: false,
  },
  enabledByDefault: true,
};
