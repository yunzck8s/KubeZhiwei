import type { AgentTool } from '@earendil-works/pi-agent-core';
import type { SseEmitter } from '../harness/types.ts';
import type {
  KubeaPlugin,
  KubeaPluginAPI,
  PluginSnapshot,
  PluginStatusRecord,
  PluginStorageView,
  TelemetryAPI,
  TurnScopeInfo,
} from './api.ts';
import { sanitizePluginConfig } from './capabilities.ts';
import { TurnBudgetController } from './budget.ts';
import { TurnCommandRegistry } from './commandRegistry.ts';
import { TurnContextPipeline } from './contextPipeline.ts';
import { TurnEventBus } from './eventBus.ts';
import type { PluginRegistry } from './registry.ts';
import { TurnToolRegistry } from './toolRegistry.ts';

export const NOOP_TELEMETRY_API: TelemetryAPI = {
  async startSpan(_name, _attrs, fn) {
    return await fn({
      traceId: '',
      spanId: '',
      traceparent: '',
      setAttributes: () => {},
      addEvent: () => {},
      setError: () => {},
    });
  },
  recordMetric: () => {},
};

export interface CreateTurnExtensionRuntimeOptions {
  registry: PluginRegistry;
  scope: TurnScopeInfo;
  baseTools: readonly AgentTool<any>[];
  storage: PluginStorageView;
  budget: TurnBudgetController;
  signal: AbortSignal;
  pluginSnapshot?: PluginSnapshot;
  enabledOverrides?: Record<string, boolean | undefined>;
  emitSse?: SseEmitter;
  telemetry?: TelemetryAPI;
}

export interface TurnExtensionRuntime {
  readonly scope: TurnScopeInfo;
  readonly tools: TurnToolRegistry;
  readonly commands: TurnCommandRegistry;
  readonly events: TurnEventBus;
  readonly context: TurnContextPipeline;
  readonly storage: PluginStorageView;
  readonly budget: TurnBudgetController;
  readonly statuses: readonly PluginStatusRecord[];
  readonly activePluginIds: readonly string[];
  setup(): Promise<void>;
  dispose(): Promise<void>;
  isDisposed(): boolean;
}

/**
 * Per-turn isolated extension runtime.
 * - Instantiates fresh plugin objects from factories on every turn (zero cross-user shared mutable state).
 * - Runs `setup(api)` in deterministic topological + ID order, then freezes registries/pipelines.
 * - Guarantees reverse-order `dispose()` + timer/listener cleanup in `finally`, even after partial init failure.
 */
export function createTurnExtensionRuntime(opts: CreateTurnExtensionRuntimeOptions): TurnExtensionRuntime {
  const { active: factories, statuses: initialStatuses } = opts.registry.resolveEnabledForTurn(
    opts.scope.sessionKind,
    opts.pluginSnapshot,
    opts.enabledOverrides,
  );
  const statuses: PluginStatusRecord[] = [...initialStatuses];
  const tools = new TurnToolRegistry(opts.baseTools);
  const commands = new TurnCommandRegistry();
  const events = new TurnEventBus({
    sessionId: opts.scope.sessionId,
    turnId: opts.scope.turnId,
    emitSse: opts.emitSse,
    onListenerError: (pluginId, _ev, err) => {
      opts.registry.recordFailure(pluginId, err);
    },
  });
  const context = new TurnContextPipeline({
    onHookError: (pluginId, _stage, err) => {
      opts.registry.recordFailure(pluginId, err);
    },
  });
  const telemetry = opts.telemetry ?? NOOP_TELEMETRY_API;
  const timers = new Set<ReturnType<typeof setTimeout> | ReturnType<typeof setInterval>>();
  const initializedPlugins: KubeaPlugin[] = [];
  const activePluginIds: string[] = [];
  const frozenScope = Object.freeze({ ...opts.scope });

  let frozen = false;
  let disposed = false;
  let setupStarted = false;

  const buildScopedApi = (plugin: KubeaPlugin): KubeaPluginAPI => {
    const m = plugin.manifest;
    const caps = new Set(m.capabilities);
    const pluginConfig = sanitizePluginConfig(m, opts.pluginSnapshot?.[m.id]?.config);

    const storageView: PluginStorageView = {
      archiveOutput: (input) => {
        if (!caps.has('storage.archive')) {
          throw new Error(`Plugin "${m.id}" lacks capability "storage.archive"`);
        }
        return opts.storage.archiveOutput(input);
      },
      recallOutput: (input) => {
        if (!caps.has('storage.recall')) {
          throw new Error(`Plugin "${m.id}" lacks capability "storage.recall"`);
        }
        return opts.storage.recallOutput(input);
      },
      getState: <T = unknown>(key: string) => {
        if (!caps.has('storage.state')) {
          throw new Error(`Plugin "${m.id}" lacks capability "storage.state"`);
        }
        return opts.storage.getState<T>(`${m.id}:${key}`);
      },
      setState: <T = unknown>(key: string, value: T) => {
        if (!caps.has('storage.state')) {
          throw new Error(`Plugin "${m.id}" lacks capability "storage.state"`);
        }
        opts.storage.setState<T>(`${m.id}:${key}`, value);
      },
    };

    const telemetryView: TelemetryAPI = caps.has('telemetry.record')
      ? telemetry
      : NOOP_TELEMETRY_API;

    const budgetView = caps.has('budget.read')
      ? opts.budget.createView()
      : {
          getSnapshot: () => {
            throw new Error(`Plugin "${m.id}" lacks capability "budget.read"`);
          },
          isExhausted: () => {
            throw new Error(`Plugin "${m.id}" lacks capability "budget.read"`);
          },
        };

    return Object.freeze({
      scope: frozenScope,
      tools: tools.createView(m.id, {
        canRegister: caps.has('tools.register'),
        canDiscover: caps.has('tools.discover'),
      }),
      commands: commands.createView(m.id, caps.has('commands.register')),
      events: events.createView(m.id, {
        canSubscribe: caps.has('events.subscribe'),
        canEmit: caps.has('events.emit'),
        isFrozen: () => frozen,
      }),
      context: context.createView(m.id, {
        canTransformToolOutput: caps.has('tool.output.transform'),
        canTransformContext: caps.has('context.transform'),
      }),
      storage: storageView,
      telemetry: telemetryView,
      budget: budgetView,
      config: pluginConfig,
      signal: opts.signal,
      registerTimer: (timer: ReturnType<typeof setTimeout> | ReturnType<typeof setInterval>) => {
        if (disposed) {
          clearTimeout(timer);
          clearInterval(timer);
          return;
        }
        timers.add(timer);
      },
    });
  };

  const updateStatus = (id: string, status: PluginStatusRecord['status'], reason?: string) => {
    const idx = statuses.findIndex((s) => s.id === id);
    if (idx >= 0) {
      statuses[idx] = { ...statuses[idx], status, ...(reason ? { reason } : {}) };
    }
  };

  const dispose = async (): Promise<void> => {
    if (disposed) return;
    disposed = true;
    for (const timer of timers) {
      clearTimeout(timer);
      clearInterval(timer);
    }
    timers.clear();
    // Reverse order disposal, isolating errors so every plugin gets cleaned up.
    const toDispose = [...initializedPlugins].reverse();
    initializedPlugins.length = 0;
    for (const plugin of toDispose) {
      if (typeof plugin.dispose !== 'function') continue;
      try {
        await plugin.dispose();
      } catch (err) {
        opts.registry.recordFailure(plugin.manifest.id, err);
      }
    }
    events.dispose();
  };

  return {
    scope: frozenScope,
    tools,
    commands,
    events,
    context,
    storage: opts.storage,
    budget: opts.budget,
    statuses,
    activePluginIds,

    async setup(): Promise<void> {
      if (setupStarted) return;
      setupStarted = true;
      const failedIds = new Set<string>();

      try {
        for (const factory of factories) {
          const m = factory.manifest;
          const failedDep = m.requires.find((reqId) => failedIds.has(reqId));
          if (failedDep) {
            failedIds.add(m.id);
            updateStatus(m.id, 'disabled', `dependency "${failedDep}" failed setup`);
            continue;
          }
          const instance = factory.create();
          const api = buildScopedApi(instance);
          try {
            await instance.setup(api);
            initializedPlugins.push(instance);
            activePluginIds.push(m.id);
            opts.registry.recordSuccess(m.id);
          } catch (err) {
            failedIds.add(m.id);
            opts.registry.recordFailure(m.id, err);
            const reason = err instanceof Error ? err.message : String(err);
            updateStatus(m.id, 'degraded', reason);
            // Attempt immediate cleanup of partially initialized plugin
            if (typeof instance.dispose === 'function') {
              await Promise.resolve(instance.dispose()).catch(() => {});
            }
            if (m.core) {
              throw err;
            }
          }
        }
        frozen = true;
        tools.freeze();
        commands.freeze();
        context.freeze();
      } catch (err) {
        await dispose();
        throw err;
      }
    },

    dispose,
    isDisposed: () => disposed,
  };
}
