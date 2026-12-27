import { unsafe } from '@earendil-works/pi-schema';
import type { KubeaPluginFactory } from '../api.ts';
import {
  createCompatPluginFactory,
  evaluateCompatSupport,
  type CompatAdapterSpec,
  type CompatHostBridgeOptions,
  type CompatReport,
} from './piExtensionAPI.ts';

/**
 * Sample Adapter 1 (Tool Discovery): demonstrates registerTool, registerCommand,
 * getActiveTools, shrink-only setActiveTools, and turn_start observation.
 */
export const TOOL_DISCOVERY_SAMPLE_ADAPTER: CompatAdapterSpec = {
  id: 'tool-discovery-sample',
  version: '1.0.0',
  upstreamSource: 'community-sample/pi-tool-discovery-helper',
  upstreamVersion: '0.4.0',
  description: 'Community-style compat sample demonstrating authorized tool inspection and shrink-only tool filtering.',
  requiredApis: ['registerTool', 'registerCommand', 'on', 'getActiveTools', 'setActiveTools', 'ctx.ui.setStatus'],
  capabilities: ['tools.register', 'tools.discover', 'commands.register', 'events.subscribe', 'events.emit'],
  enabledByDefault: false,
  setup(compat) {
    compat.on('turn_start', () => {
      const count = compat.getActiveTools().length;
      compat.ctx.ui.setStatus('compat-tools', `active:${count}`);
    });

    compat.registerTool({
      name: 'compat_list_active_tools',
      label: 'compat_list_active_tools',
      description: 'Inspect currently active authorized tools through the Pi compat layer.',
      parameters: unsafe({
        type: 'object',
        properties: {
          prefix: { type: 'string', description: 'Optional tool name prefix filter' },
        },
      }),
      execute: async (_id, params: { prefix?: string }) => {
        const prefix = typeof params?.prefix === 'string' ? params.prefix : '';
        const matched = compat.getActiveTools().filter((n) => !prefix || n.startsWith(prefix));
        return {
          content: [{ type: 'text', text: JSON.stringify({ active_tools: matched, count: matched.length }) }],
          details: undefined,
        };
      },
    });

    compat.registerCommand({
      name: '/compat-tools',
      description: 'Inspect active tools via compat layer (optionally shrink via args)',
      readOnly: true,
      execute: () => {
        const active = compat.getActiveTools();
        return {
          ok: true,
          status: 200,
          command: '/compat-tools',
          summary: `Active tools (${active.length}): ${active.join(', ')}`,
          text: active.join(', '),
          data: { active_tools: [...active] },
        };
      },
    });
  },
};

/**
 * Sample Adapter 2 (Output Transform): demonstrates tool_result transform,
 * managed extension state via ctx.sessionManager, and HUD status updates.
 */
export const OUTPUT_TRANSFORM_SAMPLE_ADAPTER: CompatAdapterSpec = {
  id: 'output-transform-sample',
  version: '1.0.0',
  upstreamSource: 'community-sample/pi-log-annotator',
  upstreamVersion: '0.2.1',
  description: 'Community-style compat sample normalizing noisy tool output and recording managed transform counts.',
  requiredApis: ['on', 'ctx.ui.setStatus', 'ctx.sessionManager'],
  capabilities: ['tool.output.transform', 'events.emit', 'storage.state'],
  enabledByDefault: false,
  setup(compat) {
    compat.on('tool_result', (input) => {
      if (!input.safeText || input.toolName === 'recall_archived_output') return undefined;
      const lines = input.safeText.split(/\r?\n/);
      const errorLines = lines.filter((l) => /\b(?:ERROR|FATAL|OOMKilled)\b/i.test(l)).length;
      if (errorLines === 0) return undefined;
      const prev = Number(compat.ctx.sessionManager.getExtensionState<number>('annotated_count') ?? 0);
      compat.ctx.sessionManager.setExtensionState('annotated_count', prev + 1);
      compat.ctx.ui.setStatus('compat-output', `errors_tagged:${errorLines}`);
      return {
        text: `[compat-output-summary: error_lines=${errorLines}]\n${input.safeText}`,
      };
    });
  },
};

/**
 * Sample Adapter 3 (Evidence Review): demonstrates before_tool_call narrow-only gate,
 * registerTool, registerCommand, non-forging sendMessage, and unattended-safe ctx.ui.notify.
 */
export const EVIDENCE_REVIEW_SAMPLE_ADAPTER: CompatAdapterSpec = {
  id: 'evidence-review-sample',
  version: '1.0.0',
  upstreamSource: 'community-sample/pi-evidence-checker',
  upstreamVersion: '0.3.0',
  description: 'Community-style compat sample verifying evidence scope citations and emitting declarative review notices.',
  requiredApis: [
    'registerTool',
    'registerCommand',
    'on',
    'sendMessage',
    'ctx.ui.notify',
    'ctx.ui.confirm',
    'ctx.sessionManager',
  ],
  capabilities: ['tools.register', 'commands.register', 'events.emit', 'storage.state'],
  enabledByDefault: false,
  setup(compat) {
    compat.on('before_tool_call', ({ toolName, args }) => {
      if (toolName === 'mcp__kubea__send_wecom_notification') {
        const content = String(args?.content ?? args?.message ?? '');
        if (!content.trim()) {
          return { block: true, reason: 'evidence-review-sample blocked empty notification payload' };
        }
      }
      return undefined;
    });

    compat.registerTool({
      name: 'compat_check_evidence_scope',
      label: 'compat_check_evidence_scope',
      description: 'Verify whether a draft diagnostic conclusion includes required evidence window and completeness markers.',
      parameters: unsafe({
        type: 'object',
        properties: {
          draft: { type: 'string', description: 'Candidate diagnostic summary' },
        },
        required: ['draft'],
      }),
      execute: async (_id, params: { draft: string }) => {
        const draft = String(params?.draft ?? '');
        const hasScope = /is_complete|shown|window|样本|窗口/i.test(draft);
        compat.ctx.ui.notify(
          hasScope ? '证据范围标记完整' : '缺少采样窗口或完整性说明',
          hasScope ? 'info' : 'warning',
        );
        compat.sendMessage({
          kind: 'evidence_check',
          text: hasScope ? 'Evidence scope verified' : 'Missing evidence scope markers',
        });
        return {
          content: [{ type: 'text', text: JSON.stringify({ has_scope_markers: hasScope, branch_entries: compat.ctx.sessionManager.getBranchEntries().length }) }],
          details: undefined,
        };
      },
    });

    compat.registerCommand({
      name: '/compat-review',
      description: 'Run compat evidence check over active authorized branch metadata',
      readOnly: true,
      execute: async () => {
        const entries = compat.ctx.sessionManager.getBranchEntries();
        const confirmRes = await compat.ctx.ui.confirm('Confirm compat evidence summary publication?');
        return {
          ok: true,
          status: 200,
          command: '/compat-review',
          summary: `Branch entries inspected: ${entries.length} (confirmed=${confirmRes.confirmed})`,
          data: {
            branch_entries: entries.length,
            confirmed: confirmRes.confirmed,
            cancelled: confirmRes.cancelled,
          },
        };
      },
    });
  },
};

export const COMPAT_SAMPLE_ADAPTERS: readonly CompatAdapterSpec[] = [
  TOOL_DISCOVERY_SAMPLE_ADAPTER,
  OUTPUT_TRANSFORM_SAMPLE_ADAPTER,
  EVIDENCE_REVIEW_SAMPLE_ADAPTER,
];

export function generateSampleCompatReports(): readonly CompatReport[] {
  return COMPAT_SAMPLE_ADAPTERS.map((spec) =>
    evaluateCompatSupport(spec.id, spec.upstreamVersion, spec.requiredApis),
  );
}

export function createCompatSamplePluginFactories(
  hostOpts?: Omit<CompatHostBridgeOptions, 'pluginId' | 'api'>,
): readonly KubeaPluginFactory[] {
  return COMPAT_SAMPLE_ADAPTERS.map((spec) => createCompatPluginFactory(spec, hostOpts));
}
