import type { AgentTool, AgentToolResult } from '@earendil-works/pi-agent-core';
import { unsafe } from '@earendil-works/pi-schema';
import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import {
  CODEMODE_MANIFEST,
  CODEMODE_TOOL_NAME,
  DEFAULT_CODEMODE_MAX_CALLS,
  DEFAULT_CODEMODE_MAX_CONCURRENT_CALLBACKS,
  DEFAULT_CODEMODE_MAX_PER_POD,
  DEFAULT_CODEMODE_MAX_PER_USER,
  DEFAULT_CODEMODE_MAX_RETURN_BYTES,
  DEFAULT_CODEMODE_MEMORY_LIMIT_MIB,
  DEFAULT_CODEMODE_TIMEOUT_MS,
} from './manifest.ts';
import {
  CodemodeConcurrencyLimiter,
  defaultCodemodeLimiter,
  executeCodemodeScript,
  filterCodemodeAllowedTools,
  isCodemodeAllowedReadonlyTool,
  type CodemodeHostCallAudit,
  type CodemodeHostCallAuthorization,
  type CodemodeHostCallContext,
} from './sandboxBridge.ts';

export interface CodemodePluginDeps {
  authorizeHostCall?: (ctx: CodemodeHostCallContext) => Promise<CodemodeHostCallAuthorization>;
  finalizeHostCall?: (audit: CodemodeHostCallAudit) => void;
  limiter?: CodemodeConcurrencyLimiter;
  now?: () => number;
}

function readNum(cfg: Readonly<Record<string, unknown>>, key: string, fallback: number): number {
  const v = cfg[key];
  return typeof v === 'number' && Number.isFinite(v) && v > 0 ? Math.floor(v) : fallback;
}

export function createCodemodePluginFactory(deps: CodemodePluginDeps = {}): KubeaPluginFactory {
  return {
    manifest: CODEMODE_MANIFEST,
    create(): KubeaPlugin {
      let activeInTurn = false;
      return {
        manifest: CODEMODE_MANIFEST,
        setup(api) {
          const maxCalls =
            api.config.max_tool_calls !== undefined
              ? readNum(api.config, 'max_tool_calls', DEFAULT_CODEMODE_MAX_CALLS)
              : readNum(api.config, 'max_calls', DEFAULT_CODEMODE_MAX_CALLS);
          const maxCodeBytes = readNum(api.config, 'max_code_bytes', 65_536);
          const timeoutMs = readNum(api.config, 'timeout_ms', DEFAULT_CODEMODE_TIMEOUT_MS);
          const memoryLimitMiB = readNum(api.config, 'memory_limit_mib', DEFAULT_CODEMODE_MEMORY_LIMIT_MIB);
          const maxReturnBytes = readNum(api.config, 'max_return_bytes', DEFAULT_CODEMODE_MAX_RETURN_BYTES);
          const maxConcurrentCallbacks = readNum(
            api.config,
            'max_concurrent_callbacks',
            DEFAULT_CODEMODE_MAX_CONCURRENT_CALLBACKS,
          );
          const limiter =
            deps.limiter ??
            (api.config.max_per_user_concurrent !== undefined || api.config.max_pod_concurrent !== undefined
              ? new CodemodeConcurrencyLimiter({
                  maxPerUser: readNum(api.config, 'max_per_user_concurrent', DEFAULT_CODEMODE_MAX_PER_USER),
                  maxPerPod: readNum(api.config, 'max_pod_concurrent', DEFAULT_CODEMODE_MAX_PER_POD),
                })
              : defaultCodemodeLimiter);

          const tool: AgentTool<any> = {
            name: CODEMODE_TOOL_NAME,
            label: CODEMODE_TOOL_NAME,
            description:
              'Run a read-only JavaScript analysis script inside a QuickJS/WASI sandbox to correlate multiple KubeZhiwei/K8s read-only MCP queries and return a compact aggregated conclusion (max 20 calls, 30s, 64 MiB VM heap, 16 KiB output; zero FS/network/env access).',
            parameters: unsafe({
              type: 'object',
              properties: {
                code: {
                  type: 'string',
                  description:
                    'Async JS body using `await tools.<tool_name>(args)` (only authorized read-only MCP tools are exposed) and returning a JSON-serializable summary.',
                },
                description: {
                  type: 'string',
                  description: 'Concise summary of the read-only aggregation being performed.',
                },
              },
              required: ['code'],
            }),
            execute: async (
              toolCallId: string,
              params: { code: string; description?: string },
              signal?: AbortSignal,
            ): Promise<AgentToolResult<undefined>> => {
              // Enforce max 1 active script per turn (plan §8.1).
              if (activeInTurn) {
                return {
                  content: [{ type: 'text', text: 'ERROR: 每回合最多同时运行 1 个 Code Mode 分析脚本，请等待当前脚本完成。' }],
                  details: undefined,
                  isError: true,
                };
              }
              activeInTurn = true;
              try {
                const authorizedNow = api.tools.getAuthorizedTools();
                const summary = await executeCodemodeScript({
                  code: params?.code ?? '',
                  description: params?.description,
                  parentToolCallId: toolCallId,
                  userId: api.scope.userId,
                  authorizedTools: authorizedNow,
                  isToolAuthorized: (name) => api.tools.getAuthorizedTools().some((t) => t.name === name),
                  isBudgetExhausted: () => api.budget.isExhausted(),
                  authorizeHostCall: deps.authorizeHostCall,
                  finalizeHostCall: deps.finalizeHostCall,
                  limiter,
                  maxCalls,
                  maxCodeBytes,
                  timeoutMs,
                  memoryLimitMiB,
                  maxReturnBytes,
                  maxConcurrentCallbacks,
                  signal: signal ?? api.signal,
                  now: deps.now,
                });
                api.events.emitPluginEvent('codemode_executed', {
                  ok: summary.ok,
                  calls_made: summary.callsMade,
                  denied_calls: summary.deniedCalls,
                  duration_ms: summary.durationMs,
                  returned_bytes: summary.bytes,
                  truncated: summary.truncated,
                  ...(summary.errorKind ? { error_kind: summary.errorKind } : {}),
                });
                return {
                  content: [{ type: 'text', text: summary.text }],
                  details: undefined,
                  ...(summary.ok ? {} : { isError: true }),
                };
              } finally {
                activeInTurn = false;
              }
            },
          };

          api.tools.registerTool(tool);
        },
        dispose() {
          activeInTurn = false;
        },
      };
    },
  };
}

export {
  CODEMODE_MANIFEST,
  CODEMODE_TOOL_NAME,
  CodemodeConcurrencyLimiter,
  defaultCodemodeLimiter,
  executeCodemodeScript,
  filterCodemodeAllowedTools,
  isCodemodeAllowedReadonlyTool,
  type CodemodeHostCallAudit,
  type CodemodeHostCallAuthorization,
  type CodemodeHostCallContext,
};
