import type { AgentMessage } from '@earendil-works/pi-agent-core';
import type {
  ContextTransformInput,
  ContextTransformResult,
  PluginContextPipelineView,
  ToolTransformInput,
  ToolTransformResult,
} from './api.ts';

interface ToolHook {
  readonly pluginId: string;
  readonly priority: number;
  readonly order: number;
  readonly fn: (input: ToolTransformInput) => Promise<ToolTransformResult | void> | ToolTransformResult | void;
}

interface ContextHook {
  readonly pluginId: string;
  readonly priority: number;
  readonly order: number;
  readonly fn: (input: ContextTransformInput) => Promise<ContextTransformResult | void> | ContextTransformResult | void;
}

export interface ContextPipelineOptions {
  onHookError?: (pluginId: string, stage: 'tool_result' | 'context', err: unknown) => void;
}

/**
 * Per-turn ordered context & tool-output transformation pipeline.
 * - Pure transform failures NEVER drop real tool execution status or mutate original history.
 * - Passes immutable shallow snapshots into hooks so plugins cannot mutate raw Pi arrays in place.
 */
export class TurnContextPipeline {
  private readonly toolHooks: ToolHook[] = [];
  private readonly contextHooks: ContextHook[] = [];
  private readonly onHookError?: ContextPipelineOptions['onHookError'];
  private hookSeq = 0;
  private frozen = false;

  constructor(opts: ContextPipelineOptions = {}) {
    this.onHookError = opts.onHookError;
  }

  freeze(): void {
    this.frozen = true;
    this.toolHooks.sort((a, b) => a.priority - b.priority || a.order - b.order);
    this.contextHooks.sort((a, b) => a.priority - b.priority || a.order - b.order);
  }

  addToolResultHook(pluginId: string, fn: ToolHook['fn'], priority = 100): void {
    if (this.frozen) {
      throw new Error(`Plugin "${pluginId}" cannot register tool result hook after setup freeze`);
    }
    this.toolHooks.push({ pluginId, priority, order: ++this.hookSeq, fn });
  }

  addContextHook(pluginId: string, fn: ContextHook['fn'], priority = 100): void {
    if (this.frozen) {
      throw new Error(`Plugin "${pluginId}" cannot register context hook after setup freeze`);
    }
    this.contextHooks.push({ pluginId, priority, order: ++this.hookSeq, fn });
  }

  async runToolResultTransforms(input: ToolTransformInput): Promise<ToolTransformResult & { changed: boolean }> {
    let currentText = input.safeText;
    let changed = false;
    let repetitions: number | undefined;
    let refId: string | undefined;
    let archivedBytes: number | undefined;
    let originalBytes = input.originalBytes;
    let sourceTruncated = input.sourceTruncated;
    let archiveFailed = false;

    for (const hook of this.toolHooks) {
      try {
        const res = await hook.fn(
          Object.freeze({
            ...input,
            safeText: currentText,
            sourceTruncated,
            ...(originalBytes !== undefined ? { originalBytes } : {}),
          }),
        );
        if (!res || typeof res.text !== 'string') continue;
        if (res.text !== currentText) {
          currentText = res.text;
          changed = true;
        }
        if (res.repetitions !== undefined) repetitions = res.repetitions;
        if (res.refId) refId = res.refId;
        if (res.archivedBytes !== undefined) archivedBytes = res.archivedBytes;
        if (res.originalBytes !== undefined) originalBytes = res.originalBytes;
        if (res.sourceTruncated) sourceTruncated = true;
        if (res.archiveFailed) archiveFailed = true;
      } catch (err) {
        // Pure transform errors retain the previous safe output and never fail the tool call.
        this.onHookError?.(hook.pluginId, 'tool_result', err);
      }
    }

    return {
      text: currentText,
      changed,
      ...(repetitions !== undefined ? { repetitions } : {}),
      ...(refId ? { refId } : {}),
      ...(archivedBytes !== undefined ? { archivedBytes } : {}),
      ...(originalBytes !== undefined ? { originalBytes } : {}),
      ...(sourceTruncated ? { sourceTruncated } : {}),
      ...(archiveFailed ? { archiveFailed } : {}),
    };
  }

  async runContextTransforms(input: ContextTransformInput): Promise<ContextTransformResult> {
    let currentMessages: AgentMessage[] = [...input.messages];
    let prunedCount = 0;
    let compacted = false;
    let preTokens: number | undefined;
    let postTokens: number | undefined;
    let summary: string | undefined;
    let modelUsed: string | undefined;

    for (const hook of this.contextHooks) {
      try {
        const res = await hook.fn(
          Object.freeze({
            ...input,
            messages: Object.freeze([...currentMessages]),
          }),
        );
        if (!res || !Array.isArray(res.messages)) continue;
        // Guardrail: a plugin context transform must NEVER strip leading system prompt messages.
        const hadLeadingSystem = currentMessages[0]?.role === 'system';
        const keepsLeadingSystem = !hadLeadingSystem || res.messages[0]?.role === 'system';
        if (!keepsLeadingSystem) {
          this.onHookError?.(hook.pluginId, 'context', new Error('plugin attempted to strip leading system message'));
          continue;
        }
        currentMessages = [...res.messages];
        if (typeof res.prunedCount === 'number') prunedCount += res.prunedCount;
        if (res.compacted) compacted = true;
        if (res.preTokens !== undefined) preTokens = res.preTokens;
        if (res.postTokens !== undefined) postTokens = res.postTokens;
        if (res.summary !== undefined) summary = res.summary;
        if (res.modelUsed !== undefined) modelUsed = res.modelUsed;
      } catch (err) {
        this.onHookError?.(hook.pluginId, 'context', err);
      }
    }

    return {
      messages: currentMessages,
      prunedCount,
      compacted,
      ...(preTokens !== undefined ? { preTokens } : {}),
      ...(postTokens !== undefined ? { postTokens } : {}),
      ...(summary !== undefined ? { summary } : {}),
      ...(modelUsed !== undefined ? { modelUsed } : {}),
    };
  }

  createView(
    pluginId: string,
    opts: { canTransformToolOutput: boolean; canTransformContext: boolean },
  ): PluginContextPipelineView {
    return {
      transformToolResult: (handler, priority) => {
        if (!opts.canTransformToolOutput) {
          throw new Error(`Plugin "${pluginId}" lacks capability "tool.output.transform"`);
        }
        this.addToolResultHook(pluginId, handler, priority);
      },
      transformContext: (handler, priority) => {
        if (!opts.canTransformContext) {
          throw new Error(`Plugin "${pluginId}" lacks capability "context.transform"`);
        }
        this.addContextHook(pluginId, handler, priority);
      },
    };
  }
}
