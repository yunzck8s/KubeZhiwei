import type { PluginEventName } from '../api.ts';

export type CompatEventCategory = 'observe' | 'transform' | 'gate';

export class UnsupportedCompatApiError extends Error {
  readonly code = 'unsupported_compat_api';
  readonly apiName: string;
  readonly pluginId: string;
  readonly alternative: string;

  constructor(pluginId: string, apiName: string, alternative: string) {
    super(
      `Unsupported compat API "${apiName}" requested by "${pluginId}". Use KubeZhiwei alternative: ${alternative}`,
    );
    this.name = 'UnsupportedCompatApiError';
    this.pluginId = pluginId;
    this.apiName = apiName;
    this.alternative = alternative;
  }
}

export const COMPAT_OBSERVE_EVENTS: ReadonlySet<PluginEventName> = new Set<PluginEventName>([
  'turn_start',
  'turn_end',
  'step_start',
  'step_end',
  'tool_start',
  'tool_end',
  'prune_decision',
  'compaction',
  'plugin_event',
]);

export const COMPAT_TRANSFORM_EVENTS: ReadonlySet<string> = new Set(['tool_result', 'context']);
export const COMPAT_GATE_EVENTS: ReadonlySet<string> = new Set(['before_tool_call']);

export interface CompatGateInput {
  readonly toolName: string;
  readonly toolCallId: string;
  readonly args: Readonly<Record<string, unknown>>;
}

export interface CompatGateDecision {
  readonly block?: boolean;
  readonly reason?: string;
}

export type CompatGateHandler = (
  input: CompatGateInput,
) => Promise<CompatGateDecision | void> | CompatGateDecision | void;

export function classifyCompatEvent(
  pluginId: string,
  eventName: string,
): { category: CompatEventCategory; normalized: string } {
  const normalized = eventName.trim();
  if (COMPAT_OBSERVE_EVENTS.has(normalized as PluginEventName)) {
    return { category: 'observe', normalized };
  }
  if (COMPAT_TRANSFORM_EVENTS.has(normalized)) {
    return { category: 'transform', normalized };
  }
  if (COMPAT_GATE_EVENTS.has(normalized)) {
    return { category: 'gate', normalized };
  }
  throw new UnsupportedCompatApiError(
    pluginId,
    `on("${eventName}")`,
    'declare supported observe/transform/gate lifecycle events or isolate custom hooks in L3 RPC',
  );
}

/**
 * Narrow-only gate registry for compat `before_tool_call` hooks.
 * Hooks may ONLY add extra restrictions (`block: true`); they can NEVER override host `permissionGate`
 * to allow a blocked or unapproved tool.
 */
export class CompatGateRegistry {
  private readonly hooks: Array<{ pluginId: string; fn: CompatGateHandler }> = [];
  private frozen = false;

  addGate(pluginId: string, fn: CompatGateHandler): void {
    if (this.frozen) {
      throw new Error(`Compat plugin "${pluginId}" cannot register before_tool_call gate after setup freeze`);
    }
    this.hooks.push({ pluginId, fn });
  }

  freeze(): void {
    this.frozen = true;
  }

  async evaluate(input: CompatGateInput): Promise<{ block: boolean; reason?: string; pluginId?: string }> {
    const frozenInput: CompatGateInput = Object.freeze({
      toolName: input.toolName,
      toolCallId: input.toolCallId,
      args: Object.freeze({ ...input.args }),
    });
    for (const hook of this.hooks) {
      try {
        const res = await hook.fn(frozenInput);
        if (res?.block) {
          return {
            block: true,
            reason: res.reason?.trim() || `兼容插件 ${hook.pluginId} 阻断了工具 ${input.toolName}`,
            pluginId: hook.pluginId,
          };
        }
      } catch (err) {
        // Fail closed on gate hook failure so a broken gate cannot silently permit unsafe calls.
        return {
          block: true,
          reason: `兼容插件 ${hook.pluginId} 阻断钩子异常（fail-closed）: ${err instanceof Error ? err.message : String(err)}`,
          pluginId: hook.pluginId,
        };
      }
    }
    return { block: false };
  }
}
