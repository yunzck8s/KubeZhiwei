import type { PluginManifest } from '../../extensions/api.ts';

export const WORKSPACE_CHECKPOINTS_MANIFEST: PluginManifest = {
  id: 'workspace-checkpoints',
  version: '1.0.0',
  apiVersion: 1,
  description:
    'Out-of-workspace content-addressed file checkpoints around Write/Edit/MultiEdit/Bash with redacted diffs, conflict-checked restore, and pre-restore protection snapshots.',
  capabilities: ['events.subscribe', 'events.emit', 'storage.state'],
  sessionKinds: ['chat'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      max_checkpoints: {
        type: 'number',
        default: 30,
        description: 'Maximum retained checkpoints per session (default 30)',
      },
      max_total_bytes: {
        type: 'number',
        default: 268435456,
        description: 'Maximum deduped blob storage bytes per session (default 256 MiB)',
      },
      max_file_bytes: {
        type: 'number',
        default: 10485760,
        description: 'Maximum single file size included in checkpoints (default 10 MiB)',
      },
      max_scan_files: {
        type: 'number',
        default: 2000,
        description: 'Maximum workspace files scanned during Bash manifest diffing (default 2000)',
      },
    },
    additionalProperties: false,
  },
  enabledByDefault: true,
};
