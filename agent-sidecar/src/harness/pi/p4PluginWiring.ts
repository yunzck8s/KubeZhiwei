import { checkScopedToolDecision, type ExecutionScope } from '../../chatScope.ts';
import { config } from '../../config.ts';
import type { KubeaPlugin, KubeaPluginAPI, KubeaPluginFactory } from '../../extensions/api.ts';
import { createExtCompatPluginFactory } from '../../extensions/compat/piExtensionAPI.ts';
import type { TurnExtensionRuntime } from '../../extensions/lifecycle.ts';
import type { PluginRegistry } from '../../extensions/registry.ts';
import {
  CODEMODE_MANIFEST,
  createCodemodePluginFactory,
  type CodemodeHostCallAudit,
  type CodemodeHostCallAuthorization,
  type CodemodeHostCallContext,
} from '../../plugins/codemode/index.ts';
import {
  EXTERNAL_MCP_MANIFEST,
  ExternalMcpApprovalRegistry,
  createExternalMcpPluginFactory,
  type ExternalMcpTransport,
} from '../../plugins/external-mcp/index.ts';
import { WEB_ACCESS_MANIFEST, createWebAccessPluginFactory } from '../../plugins/web-access/index.ts';
import type { createPermissionGate } from './permissionGate.ts';

export interface TurnP4Binding {
  readonly scope?: ExecutionScope;
  readonly mcpScopeToken?: string;
  readonly cluster?: string;
  readonly bffUrl: string;
  readonly sidecarToken: string;
  readonly bffFetchFn?: typeof fetch;
  readonly externalMcpTransport?: ExternalMcpTransport;
  readonly approvalRegistry: ExternalMcpApprovalRegistry;
  directActiveExternalTools: string[];
  gate?: ReturnType<typeof createPermissionGate>;
  runtime?: TurnExtensionRuntime;
  isHardStopped?: () => { stopped: boolean; reason?: string } | null;
}

/**
 * Per-turn P4 runtime bindings keyed by the turn's unique `AbortSignal`.
 * Guarantees zero cross-user shared mutable state even when a process-level `PluginRegistry`
 * is shared across concurrent turns, and auto-reclaims via WeakMap when a turn ends.
 */
const turnP4Bindings = new WeakMap<AbortSignal, TurnP4Binding>();

export interface RegisterP4PluginsOptions {
  bffUrl?: string;
  sidecarToken?: string;
  bffFetchFn?: typeof fetch;
  externalMcpTransport?: ExternalMcpTransport;
}

function createTurnAwareCodemodeFactory(): KubeaPluginFactory {
  return {
    manifest: CODEMODE_MANIFEST,
    create(): KubeaPlugin {
      let inner: KubeaPlugin | null = null;
      return {
        manifest: CODEMODE_MANIFEST,
        async setup(api: KubeaPluginAPI) {
          const binding = turnP4Bindings.get(api.signal);
          const factory = createCodemodePluginFactory({
            authorizeHostCall: async (ctx: CodemodeHostCallContext): Promise<CodemodeHostCallAuthorization> => {
              const b = turnP4Bindings.get(api.signal);
              if (!b) return { allow: false, reason: '回合 P4 安全上下文已失效，拒绝执行工具调用' };
              const hs = b.isHardStopped?.();
              if (hs?.stopped) {
                return { allow: false, reason: hs.reason ?? '循环守卫已触发硬阻断，停止后续工具调用' };
              }
              if (b.runtime && !b.runtime.tools.isAuthorized(ctx.toolName)) {
                return { allow: false, reason: `工具 ${ctx.toolName} 已被实时撤销或未获授权` };
              }
              const scopeRes = checkScopedToolDecision(ctx.toolName, b.scope);
              if (scopeRes.denyReason) {
                return { allow: false, reason: scopeRes.denyReason };
              }
              return { allow: true };
            },
            finalizeHostCall: (audit: CodemodeHostCallAudit) => {
              const b = turnP4Bindings.get(api.signal);
              const gate = b?.gate;
              if (!gate) return;
              if (audit.skipped && audit.decision === 'deny') {
                gate.recordSkippedCall(
                  audit.toolCallId,
                  audit.toolName,
                  audit.parentToolCallId,
                  audit.reason,
                  { role: 'subagent', invocationSeq: audit.invocationSeq },
                );
                return;
              }
              gate.finalizeExecutedCall(audit.toolCallId, audit.toolName, audit.args, {
                parentToolUseId: audit.parentToolCallId,
                role: 'subagent',
                invocationSeq: audit.invocationSeq,
                isError: audit.isError,
                durationMs: audit.durationMs,
                skipped: audit.skipped,
                decision: audit.decision,
                reason: audit.reason,
              });
            },
          });
          inner = factory.create();
          await inner.setup(api);
          void binding;
        },
        async dispose() {
          await inner?.dispose?.();
          inner = null;
        },
      };
    },
  };
}

function createTurnAwareExternalMcpFactory(opts?: RegisterP4PluginsOptions): KubeaPluginFactory {
  return {
    manifest: EXTERNAL_MCP_MANIFEST,
    create(): KubeaPlugin {
      let inner: KubeaPlugin | null = null;
      return {
        manifest: EXTERNAL_MCP_MANIFEST,
        async setup(api: KubeaPluginAPI) {
          const b = turnP4Bindings.get(api.signal);
          const factory = createExternalMcpPluginFactory({
            bffUrl: b?.bffUrl ?? opts?.bffUrl ?? config.kubeaBffUrl,
            sidecarToken: b?.sidecarToken ?? opts?.sidecarToken ?? config.token,
            mcpScopeToken: b?.mcpScopeToken,
            cluster: b?.cluster,
            fetchFn: b?.bffFetchFn ?? opts?.bffFetchFn,
            transport: b?.externalMcpTransport ?? opts?.externalMcpTransport,
            approvalRegistry: b?.approvalRegistry,
            onDirectActiveToolsResolved: (names) => {
              if (b) b.directActiveExternalTools = [...names];
            },
          });
          inner = factory.create();
          await inner.setup(api);
        },
        async dispose() {
          await inner?.dispose?.();
          inner = null;
        },
      };
    },
  };
}

function createTurnAwareWebAccessFactory(opts?: RegisterP4PluginsOptions): KubeaPluginFactory {
  return {
    manifest: WEB_ACCESS_MANIFEST,
    create(): KubeaPlugin {
      let inner: KubeaPlugin | null = null;
      return {
        manifest: WEB_ACCESS_MANIFEST,
        async setup(api: KubeaPluginAPI) {
          const b = turnP4Bindings.get(api.signal);
          const factory = createWebAccessPluginFactory({
            bffUrl: b?.bffUrl ?? opts?.bffUrl ?? config.kubeaBffUrl,
            sidecarToken: b?.sidecarToken ?? opts?.sidecarToken ?? config.token,
            mcpScopeToken: b?.mcpScopeToken,
            fetchFn: b?.bffFetchFn ?? opts?.bffFetchFn,
          });
          inner = factory.create();
          await inner.setup(api);
        },
        async dispose() {
          await inner?.dispose?.();
          inner = null;
        },
      };
    },
  };
}

/**
 * Register all 4 P4 optional plugins (`codemode`, `external-mcp`, `ext-compat`, `web-access`).
 * All 4 have `enabledByDefault: false` so default turn behavior remains 100% unchanged until enabled.
 */
export function registerP4DefaultPlugins(
  registry: PluginRegistry,
  opts?: RegisterP4PluginsOptions,
): PluginRegistry {
  if (!registry.has(CODEMODE_MANIFEST.id)) registry.register(createTurnAwareCodemodeFactory());
  if (!registry.has(EXTERNAL_MCP_MANIFEST.id)) registry.register(createTurnAwareExternalMcpFactory(opts));
  if (!registry.has('ext-compat')) registry.register(createExtCompatPluginFactory());
  if (!registry.has(WEB_ACCESS_MANIFEST.id)) registry.register(createTurnAwareWebAccessFactory(opts));
  return registry;
}

export interface TurnP4Handle {
  readonly approvalRegistry: ExternalMcpApprovalRegistry;
  afterSetup(runtime: TurnExtensionRuntime): void;
  bindGate(
    gate: ReturnType<typeof createPermissionGate>,
    runtime: TurnExtensionRuntime,
    isHardStopped: () => { stopped: boolean; reason?: string } | null,
  ): void;
  isApprovedReadonlyExternalTool(toolName: string): boolean;
  dispose(): void;
}

export function bindTurnP4Runtime(opts: {
  signal: AbortSignal;
  scope?: ExecutionScope;
  mcpScopeToken?: string;
  cluster?: string;
  bffUrl?: string;
  sidecarToken?: string;
  bffFetchFn?: typeof fetch;
  externalMcpTransport?: ExternalMcpTransport;
}): TurnP4Handle {
  const approvalRegistry = new ExternalMcpApprovalRegistry();
  const binding: TurnP4Binding = {
    scope: opts.scope,
    mcpScopeToken: opts.mcpScopeToken,
    cluster: opts.cluster,
    bffUrl: opts.bffUrl ?? config.kubeaBffUrl,
    sidecarToken: opts.sidecarToken ?? config.token,
    bffFetchFn: opts.bffFetchFn,
    externalMcpTransport: opts.externalMcpTransport,
    approvalRegistry,
    directActiveExternalTools: [],
  };
  turnP4Bindings.set(opts.signal, binding);

  return {
    approvalRegistry,
    afterSetup(runtime: TurnExtensionRuntime) {
      binding.runtime = runtime;
      // Preserve explicit `direct_tools_mode: "true" | "allowlist"` external MCP tools even when ToolSearch is active.
      if (binding.directActiveExternalTools.length > 0) {
        runtime.tools.unlockTools(binding.directActiveExternalTools);
      }
    },
    bindGate(gate, runtime, isHardStopped) {
      binding.gate = gate;
      binding.runtime = runtime;
      binding.isHardStopped = isHardStopped;
    },
    isApprovedReadonlyExternalTool(toolName: string): boolean {
      return approvalRegistry.isApprovedReadonly(toolName);
    },
    dispose() {
      approvalRegistry.clear();
      turnP4Bindings.delete(opts.signal);
    },
  };
}
