import type { AgentTool } from '@earendil-works/pi-agent-core';
import type {
  Capability,
  ContextTransformInput,
  ContextTransformResult,
  KubeaPlugin,
  KubeaPluginAPI,
  KubeaPluginFactory,
  PluginEventName,
  PluginManifest,
  SessionKind,
  SlashCommandDefinition,
  ToolTransformInput,
  ToolTransformResult,
} from '../api.ts';
import type { PiSessionEntry } from '../../harness/pi/sessionStore.ts';
import {
  createCompatExtensionContext,
  type CompatCompactResult,
  type CompatExtensionContext,
  type CompatUiHostHandlers,
} from './piContext.ts';
import {
  CompatGateRegistry,
  UnsupportedCompatApiError,
  classifyCompatEvent,
  type CompatGateHandler,
} from './piEvents.ts';

export const EXT_COMPAT_PLUGIN_ID = 'ext-compat';

export const EXT_COMPAT_MANIFEST: PluginManifest = {
  id: EXT_COMPAT_PLUGIN_ID,
  version: '1.0.0',
  apiVersion: 1,
  description:
    'Limited Pi ExtensionAPI compatibility layer (§3.3) mapping registerTool/registerCommand/on/getActiveTools/setActiveTools/sendMessage/ctx.ui/ctx.sessionManager with explicit unsupported errors.',
  capabilities: [
    'tools.register',
    'tools.discover',
    'commands.register',
    'events.subscribe',
    'events.emit',
    'tool.output.transform',
    'context.transform',
    'storage.state',
  ],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      allow_legacy_skills: {
        type: 'boolean',
        default: false,
        description: 'Go allowlisted flag for legacy skill compatibility mode',
      },
      strict_sandbox: {
        type: 'boolean',
        default: true,
        description: 'Go allowlisted strict sandbox enforcement flag for compat adapters',
      },
      enable_sample_adapters: {
        type: 'boolean',
        default: false,
        description: 'Enable bundled community compat sample adapters during verification',
      },
    },
    additionalProperties: false,
  },
  enabledByDefault: false,
};

export const SUPPORTED_COMPAT_APIS: ReadonlySet<string> = new Set([
  'registerTool',
  'registerCommand',
  'on',
  'getActiveTools',
  'setActiveTools',
  'sendMessage',
  'ctx.compact',
  'ctx.ui.notify',
  'ctx.ui.select',
  'ctx.ui.confirm',
  'ctx.ui.setStatus',
  'ctx.sessionManager',
]);

const UNSUPPORTED_API_ALTERNATIVES: Readonly<Record<string, string>> = {
  'ctx.ui.renderTui': 'declarative Web card via plugin_event',
  'ctx.ui.mountWidget': 'ZhiweiFloatingHud status via ctx.ui.setStatus',
  'ctx.ui.openModal': 'declarative ctx.ui.select/confirm',
  registerTuiComponent: 'declarative Web card via plugin_event',
  'ctx.readLocalFile': 'managed storage or authorized Read tool',
  'ctx.writeLocalFile': 'managed storage via ctx.sessionManager.setExtensionState',
  'ctx.execProcess': 'isolated L3 RPC runner (l3RpcRunner)',
  'ctx.spawn': 'isolated L3 RPC runner (l3RpcRunner)',
  accessHostFs: 'managed storage API',
  spawnChildProcess: 'isolated L3 RPC runner (l3RpcRunner)',
  getRawAgent: 'scoped KubeaPluginAPI / CompatExtensionAPI',
};

const FORBIDDEN_MESSAGE_ROLES = new Set(['user', 'system', 'approval', 'tool_confirm_resolved', 'tool_confirm_request']);

export interface CompatSendMessageInput {
  readonly kind?: string;
  readonly role?: string;
  readonly text: string;
  readonly metadata?: Record<string, unknown>;
}

export interface CompatExtensionAPI {
  readonly pluginId: string;
  readonly ctx: CompatExtensionContext;
  registerTool(tool: AgentTool<any>): void;
  registerCommand(def: SlashCommandDefinition): void;
  on(event: 'tool_result', handler: (input: ToolTransformInput) => Promise<ToolTransformResult | void> | ToolTransformResult | void): void;
  on(event: 'context', handler: (input: ContextTransformInput) => Promise<ContextTransformResult | void> | ContextTransformResult | void): void;
  on(event: 'before_tool_call', handler: CompatGateHandler): void;
  on(event: PluginEventName, handler: (payload: Readonly<Record<string, unknown>>) => void): () => void;
  on(event: string, handler: (...args: any[]) => any): void | (() => void);
  getActiveTools(): readonly string[];
  setActiveTools(toolNames: readonly string[]): readonly string[];
  sendMessage(msg: CompatSendMessageInput): void;
  /** Explicitly unsupported ExtensionAPI primitives — NEVER silently succeed. */
  registerTuiComponent(): never;
  getRawAgent(): never;
  accessHostFs(): never;
  spawnChildProcess(): never;
}

export interface CompatReport {
  readonly pluginId: string;
  readonly upstreamVersion: string;
  readonly compatible: boolean;
  readonly supportedApis: readonly string[];
  readonly unsupportedApis: readonly { api: string; alternative: string }[];
}

export function evaluateCompatSupport(
  pluginId: string,
  upstreamVersion: string,
  requiredApis: readonly string[],
): CompatReport {
  const supportedApis: string[] = [];
  const unsupportedApis: Array<{ api: string; alternative: string }> = [];
  for (const apiName of requiredApis) {
    if (SUPPORTED_COMPAT_APIS.has(apiName)) {
      supportedApis.push(apiName);
    } else {
      unsupportedApis.push({
        api: apiName,
        alternative: UNSUPPORTED_API_ALTERNATIVES[apiName] ?? 'rewrite against KubeaPluginAPI or isolated L3 RPC',
      });
    }
  }
  return {
    pluginId,
    upstreamVersion,
    compatible: unsupportedApis.length === 0,
    supportedApis,
    unsupportedApis,
  };
}

export interface CompatHostBridgeOptions {
  pluginId: string;
  api: KubeaPluginAPI;
  gateRegistry?: CompatGateRegistry;
  getAuthorizedBranchEntries?: () => readonly PiSessionEntry[];
  getActiveLeafEntryId?: () => string;
  requestCompact?: (opts?: { reason?: string }) => Promise<CompatCompactResult>;
  uiHandlers?: CompatUiHostHandlers;
}

export function createCompatExtensionAPI(opts: CompatHostBridgeOptions): CompatExtensionAPI {
  const { pluginId, api } = opts;
  const gateRegistry = opts.gateRegistry ?? new CompatGateRegistry();
  const ctx = createCompatExtensionContext({
    pluginId,
    api,
    getAuthorizedBranchEntries: opts.getAuthorizedBranchEntries,
    getActiveLeafEntryId: opts.getActiveLeafEntryId,
    requestCompact: opts.requestCompact,
    uiHandlers: opts.uiHandlers,
  });

  const on: CompatExtensionAPI['on'] = ((event: string, handler: (...args: any[]) => any) => {
    const cls = classifyCompatEvent(pluginId, event);
    if (cls.category === 'observe') {
      return api.events.on(cls.normalized as PluginEventName, handler);
    }
    if (cls.category === 'transform') {
      if (cls.normalized === 'tool_result') {
        api.context.transformToolResult(handler);
        return;
      }
      api.context.transformContext(handler);
      return;
    }
    gateRegistry.addGate(pluginId, handler as CompatGateHandler);
  }) as CompatExtensionAPI['on'];

  const compatApi: CompatExtensionAPI = {
    pluginId,
    ctx,
    registerTool(tool: AgentTool<any>): void {
      api.tools.registerTool(tool);
    },
    registerCommand(def: SlashCommandDefinition): void {
      api.commands.registerCommand(def);
    },
    on,
    getActiveTools(): readonly string[] {
      return api.tools.getActiveTools().map((t) => t.name);
    },
    setActiveTools(toolNames: readonly string[]): readonly string[] {
      const authorizedSet = new Set(api.tools.getAuthorizedTools().map((t) => t.name));
      const activeBefore = api.tools.getActiveTools().map((t) => t.name);
      const activeBeforeSet = new Set(activeBefore);
      const desired = new Set<string>();
      for (const rawName of toolNames) {
        const name = String(rawName ?? '').trim();
        if (!name) continue;
        if (!authorizedSet.has(name)) {
          throw new Error(`Compat plugin "${pluginId}" cannot enable unauthorized tool "${name}"`);
        }
        if (!activeBeforeSet.has(name)) {
          throw new Error(
            `Compat plugin "${pluginId}" setActiveTools is shrink-only and cannot expand active set with "${name}"`,
          );
        }
        desired.add(name);
      }
      const toRemove = activeBefore.filter((name) => !desired.has(name));
      if (toRemove.length > 0) {
        api.tools.revokeTools(toRemove);
      }
      return api.tools.getActiveTools().map((t) => t.name);
    },
    sendMessage(msg: CompatSendMessageInput): void {
      const role = String(msg?.role ?? '').trim().toLowerCase();
      const kind = String(msg?.kind ?? 'notice').trim().toLowerCase();
      if (FORBIDDEN_MESSAGE_ROLES.has(role) || FORBIDDEN_MESSAGE_ROLES.has(kind)) {
        throw new Error(
          `Compat plugin "${pluginId}" is forbidden from forging role/event "${role || kind}"`,
        );
      }
      const text = String(msg?.text ?? '').trim();
      if (!text) return;
      api.events.emitPluginEvent('compat_message', {
        source_plugin: pluginId,
        kind: kind || 'notice',
        text: text.slice(0, 2048),
        ...(msg.metadata ? { metadata: msg.metadata } : {}),
      });
    },
    registerTuiComponent(): never {
      throw new UnsupportedCompatApiError(pluginId, 'registerTuiComponent', 'declarative Web card via plugin_event');
    },
    getRawAgent(): never {
      throw new UnsupportedCompatApiError(pluginId, 'getRawAgent', 'scoped KubeaPluginAPI / CompatExtensionAPI');
    },
    accessHostFs(): never {
      throw new UnsupportedCompatApiError(pluginId, 'accessHostFs', 'managed storage API');
    },
    spawnChildProcess(): never {
      throw new UnsupportedCompatApiError(pluginId, 'spawnChildProcess', 'isolated L3 RPC runner (l3RpcRunner)');
    },
  };

  return Object.freeze(compatApi);
}

export interface CompatAdapterSpec {
  readonly id: string;
  readonly version: string;
  readonly upstreamSource: string;
  readonly upstreamVersion: string;
  readonly description: string;
  readonly requiredApis: readonly string[];
  readonly capabilities: readonly Capability[];
  readonly sessionKinds?: readonly SessionKind[];
  readonly enabledByDefault?: boolean;
  setup(compat: CompatExtensionAPI): void | Promise<void>;
  dispose?(): void | Promise<void>;
}

export function createCompatPluginFactory(
  spec: CompatAdapterSpec,
  hostOpts?: Omit<CompatHostBridgeOptions, 'pluginId' | 'api'>,
): KubeaPluginFactory {
  const manifest: PluginManifest = {
    id: spec.id,
    version: spec.version,
    apiVersion: 1,
    description: spec.description,
    capabilities: [...spec.capabilities],
    sessionKinds: spec.sessionKinds ? [...spec.sessionKinds] : ['chat', 'investigate', 'schedule'],
    requires: [],
    configSchema: { type: 'object', properties: {}, additionalProperties: false },
    enabledByDefault: spec.enabledByDefault ?? false,
  };

  return {
    manifest,
    create(): KubeaPlugin {
      return {
        manifest,
        async setup(api) {
          const report = evaluateCompatSupport(spec.id, spec.upstreamVersion, spec.requiredApis);
          if (!report.compatible) {
            const first = report.unsupportedApis[0];
            throw new UnsupportedCompatApiError(spec.id, first.api, first.alternative);
          }
          const compat = createCompatExtensionAPI({
            ...hostOpts,
            pluginId: spec.id,
            api,
          });
          await spec.setup(compat);
        },
        dispose: spec.dispose,
      };
    },
  };
}

export function createExtCompatPluginFactory(): KubeaPluginFactory {
  return {
    manifest: EXT_COMPAT_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: EXT_COMPAT_MANIFEST,
        setup(api) {
          api.storage.setState('compat_api_version', 1);
          api.storage.setState('allow_legacy_skills', api.config.allow_legacy_skills === true);
          api.storage.setState('strict_sandbox', api.config.strict_sandbox !== false);
          api.events.emitPluginEvent('ext_compat_ready', {
            supported_apis: [...SUPPORTED_COMPAT_APIS],
            allow_legacy_skills: api.config.allow_legacy_skills === true,
            strict_sandbox: api.config.strict_sandbox !== false,
          });
        },
      };
    },
  };
}

export { CompatGateRegistry, UnsupportedCompatApiError };
