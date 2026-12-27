import type { AgentMessage, AgentTool } from '@earendil-works/pi-agent-core';
import type { PluginSnapshot, SessionCommandResult } from '../harness/types.ts';

export type SessionKind = 'chat' | 'investigate' | 'schedule';

export type Capability =
  | 'tools.register'
  | 'tools.discover'
  | 'commands.register'
  | 'events.subscribe'
  | 'events.emit'
  | 'tool.output.transform'
  | 'context.transform'
  | 'context.compact'
  | 'storage.archive'
  | 'storage.recall'
  | 'storage.state'
  | 'telemetry.record'
  | 'budget.read';

export type PluginHealthState = 'disabled' | 'active' | 'degraded' | 'incompatible';

export interface JsonSchemaObject {
  type: 'object';
  properties?: Record<string, { type?: string; description?: string; default?: unknown; enum?: readonly unknown[] }>;
  required?: readonly string[];
  additionalProperties?: boolean;
}

export interface PluginManifest {
  readonly id: string;
  readonly version: string;
  readonly apiVersion: 1;
  readonly description: string;
  readonly capabilities: readonly Capability[];
  readonly sessionKinds: readonly SessionKind[];
  readonly requires: readonly string[];
  readonly configSchema: JsonSchemaObject;
  readonly enabledByDefault: boolean;
  readonly core?: boolean;
}

export interface TurnScopeInfo {
  readonly sessionId: string;
  readonly sdkSessionId: string;
  readonly turnId: string;
  readonly userId?: string;
  readonly sessionKind: SessionKind;
  readonly unattended: boolean;
  readonly restricted: boolean;
  readonly modelName: string;
  readonly apiProtocol: string;
  readonly contextWindow: number;
  readonly traceparent?: string;
}

export interface ToolTransformInput {
  readonly toolName: string;
  readonly toolCallId: string;
  readonly safeText: string;
  readonly isError: boolean;
  readonly sourceTruncated: boolean;
  readonly originalBytes?: number;
  readonly sessionId: string;
  readonly turnId: string;
}

export interface ToolTransformResult {
  readonly text: string;
  readonly repetitions?: number;
  readonly refId?: string;
  readonly archivedBytes?: number;
  readonly originalBytes?: number;
  readonly sourceTruncated?: boolean;
  readonly archiveFailed?: boolean;
}

export interface ContextTransformInput {
  readonly messages: readonly AgentMessage[];
  readonly contextWindow: number;
  readonly activeToolNames: readonly string[];
  readonly authorizedToolNames: ReadonlySet<string>;
  readonly lastRealInputTokens?: number;
  readonly cacheReadTokens?: number;
  readonly cacheWriteTokens?: number;
  readonly signal?: AbortSignal;
}

export interface ContextTransformResult {
  readonly messages: AgentMessage[];
  readonly prunedCount?: number;
  readonly compacted?: boolean;
  readonly preTokens?: number;
  readonly postTokens?: number;
  readonly summary?: string;
  readonly modelUsed?: string;
}

export interface ArchiveOutputInput {
  readonly sourceTool: string;
  readonly content: string;
  readonly originalBytes?: number;
  readonly sourceTruncated?: boolean;
  readonly kind?: string;
  readonly taskId?: string;
  readonly branchId?: string;
}

export interface ArchiveOutputResult {
  readonly ok: boolean;
  readonly refId?: string;
  readonly archivedBytes?: number;
  readonly originalBytes?: number;
  readonly sourceTruncated?: boolean;
  readonly expiresAt?: string;
  readonly error?: string;
}

export interface RecallArchivedInput {
  readonly refId: string;
  readonly keyword?: string;
  readonly offset?: number;
  readonly limit?: number;
}

export interface RecallArchivedResult {
  readonly ok: boolean;
  readonly status: 'ok' | 'not_found' | 'forbidden' | 'expired' | 'invalid' | 'error';
  readonly text?: string;
  readonly nextOffset?: number;
  readonly totalBytes?: number;
  readonly archivedBytes?: number;
  readonly originalBytes?: number;
  readonly sourceTruncated?: boolean;
  readonly error?: string;
}

export interface SlashCommandContext {
  readonly sessionId: string;
  readonly turnId?: string;
  readonly userId?: string;
  readonly command: string;
  readonly args: string;
  readonly signal?: AbortSignal;
  readonly getRuntimeSummary: () => TurnRuntimeInspectSnapshot;
  readonly triggerManualCompact?: (signal?: AbortSignal) => Promise<{
    compacted: boolean;
    preTokens: number;
    postTokens: number;
    modelUsed: string;
    summaryPreview?: string;
    error?: string;
  }>;
}

export interface SlashCommandDefinition {
  readonly name: string;
  readonly description: string;
  readonly readOnly: boolean;
  readonly execute: (ctx: SlashCommandContext) => Promise<SessionCommandResult> | SessionCommandResult;
}

export interface TurnRuntimeInspectSnapshot {
  readonly sessionId: string;
  readonly turnId?: string;
  readonly model: string;
  readonly protocol: string;
  readonly contextWindow: number;
  readonly estimatedTokens: number;
  readonly realInputTokens: number;
  readonly usage: {
    readonly input: number;
    readonly output: number;
    readonly cacheRead: number;
    readonly cacheWrite: number;
    readonly totalTokens: number;
    readonly estimatedCostUsd: number | null;
  };
  readonly tools: {
    readonly active: readonly string[];
    readonly deferred: readonly string[];
    readonly totalAuthorized: number;
    readonly toolSearchEnabled: boolean;
  };
  readonly compactionCount: number;
  readonly prunedCount: number;
}

export interface PluginEventEnvelope {
  readonly version: 1;
  readonly plugin_id: string;
  readonly session_id: string;
  readonly turn_id: string;
  readonly event_seq: number;
  readonly task_id?: string;
  readonly kind: string;
  readonly payload: Readonly<Record<string, unknown>>;
}

export type PluginEventName =
  | 'turn_start'
  | 'step_start'
  | 'step_end'
  | 'tool_start'
  | 'tool_end'
  | 'prune_decision'
  | 'compaction'
  | 'turn_end'
  | 'plugin_event';

export interface TelemetrySpanHandle {
  readonly traceId: string;
  readonly spanId: string;
  readonly traceparent: string;
  setAttributes(attrs: Record<string, string | number | boolean | undefined>): void;
  addEvent(name: string, attrs?: Record<string, string | number | boolean | undefined>): void;
  setError(code: string, message?: string): void;
}

export interface TelemetryAPI {
  readonly traceparent?: string;
  startSpan<T>(
    name: string,
    attrs: Record<string, string | number | boolean | undefined>,
    fn: (span: TelemetrySpanHandle) => Promise<T> | T,
  ): Promise<T>;
  recordMetric(name: string, value: number, attrs?: Record<string, string | number | boolean | undefined>): void;
}

export interface BudgetSnapshot {
  readonly steps: number;
  readonly maxSteps: number;
  readonly inputTokens: number;
  readonly outputTokens: number;
  readonly cacheReadTokens: number;
  readonly cacheWriteTokens: number;
  readonly totalTokens: number;
  readonly maxTokens: number | null;
  readonly costUsd: number | null;
  readonly maxCostUsd: number | null;
  readonly elapsedMs: number;
  readonly maxWallMs: number | null;
  readonly subagentCalls: number;
  readonly maxSubagentCalls: number | null;
}

export interface PluginToolRegistryView {
  registerTool(tool: AgentTool<any>): void;
  getAuthorizedTools(): readonly AgentTool<any>[];
  getActiveTools(): readonly AgentTool<any>[];
  getDeferredTools(): readonly AgentTool<any>[];
  setInitialActiveToolNames(names: readonly string[]): void;
  unlockTools(names: readonly string[]): readonly string[];
  revokeTools(names: readonly string[]): readonly string[];
  appendSystemPromptSection(section: string): void;
}

export interface PluginCommandRegistryView {
  registerCommand(def: SlashCommandDefinition): void;
  listCommands(): readonly { name: string; description: string; readOnly: boolean }[];
}

export interface PluginEventBusView {
  on(event: PluginEventName, listener: (payload: Readonly<Record<string, unknown>>) => void): () => void;
  emit(event: PluginEventName, payload: Record<string, unknown>): void;
  emitPluginEvent(kind: string, payload: Record<string, unknown>, taskId?: string): void;
}

export interface PluginContextPipelineView {
  transformToolResult(
    handler: (input: ToolTransformInput) => Promise<ToolTransformResult | void> | ToolTransformResult | void,
    priority?: number,
  ): void;
  transformContext(
    handler: (input: ContextTransformInput) => Promise<ContextTransformResult | void> | ContextTransformResult | void,
    priority?: number,
  ): void;
}

export interface PluginStorageView {
  archiveOutput(input: ArchiveOutputInput): Promise<ArchiveOutputResult>;
  recallOutput(input: RecallArchivedInput): Promise<RecallArchivedResult>;
  getState<T = unknown>(key: string): T | undefined;
  setState<T = unknown>(key: string, value: T): void;
}

export interface PluginBudgetView {
  getSnapshot(): BudgetSnapshot;
  isExhausted(): { exhausted: boolean; reason?: string };
}

export interface KubeaPluginAPI {
  readonly scope: TurnScopeInfo;
  readonly tools: PluginToolRegistryView;
  readonly commands: PluginCommandRegistryView;
  readonly events: PluginEventBusView;
  readonly context: PluginContextPipelineView;
  readonly storage: PluginStorageView;
  readonly telemetry: TelemetryAPI;
  readonly budget: PluginBudgetView;
  readonly config: Readonly<Record<string, unknown>>;
  readonly signal: AbortSignal;
  registerTimer(timer: ReturnType<typeof setTimeout> | ReturnType<typeof setInterval>): void;
}

export interface KubeaPlugin {
  readonly manifest: PluginManifest;
  setup(api: KubeaPluginAPI): void | Promise<void>;
  dispose?(): void | Promise<void>;
}

export interface KubeaPluginFactory {
  readonly manifest: PluginManifest;
  create(): KubeaPlugin;
}

export interface PluginStatusRecord {
  readonly id: string;
  readonly version: string;
  readonly status: PluginHealthState;
  readonly reason?: string;
}

export type { PluginSnapshot };
