import type { AgentTool, AgentToolResult } from '@earendil-works/pi-agent-core';
import { unsafe } from '@earendil-works/pi-schema';
import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import {
  buildCompactDeferredIndex,
  partitionAuthorizedTools,
  searchDeferredCatalog,
} from './catalog.ts';
import { TOOL_SEARCH_MANIFEST } from './manifest.ts';

export const TOOL_SEARCH_TOOL_NAME = 'ToolSearch';

export function createToolSearchPluginFactory(): KubeaPluginFactory {
  return {
    manifest: TOOL_SEARCH_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: TOOL_SEARCH_MANIFEST,
        setup(api) {
          const cfg = api.config as {
            max_search_results?: number;
            core_tool_limit?: number;
            max_results?: number;
            max_index_chars?: number;
          };
          const rawLimit = cfg.max_search_results ?? cfg.max_results;
          const defaultLimit = typeof rawLimit === 'number' && rawLimit > 0 ? Math.floor(rawLimit) : 6;
          const coreLimit = typeof cfg.core_tool_limit === 'number' && cfg.core_tool_limit > 0 ? Math.floor(cfg.core_tool_limit) : 20;
          const maxIndexChars = typeof cfg.max_index_chars === 'number' && cfg.max_index_chars > 200 ? Math.floor(cfg.max_index_chars) : 1800;

          const searchTool: AgentTool<any> = {
            name: TOOL_SEARCH_TOOL_NAME,
            label: TOOL_SEARCH_TOOL_NAME,
            description:
              'Search and unlock authorized deferred diagnostic, K8s, host, SLA, OOM, CRD, memory, or write tools so their full schemas become available on the next step.',
            parameters: unsafe({
              type: 'object',
              properties: {
                query: { type: 'string', description: 'Keyword, category, or tool name (e.g. "oom", "sla", "host", "crd", "k8s scale")' },
                limit: { type: 'number', description: 'Maximum tools to unlock (default 6, max 20)' },
              },
              required: ['query'],
            }),
            execute: async (
              _toolCallId: string,
              params: { query: string; limit?: number },
            ): Promise<AgentToolResult<undefined>> => {
              const query = typeof params?.query === 'string' ? params.query : '';
              const limit = typeof params?.limit === 'number' && params.limit > 0 ? params.limit : defaultLimit;
              // Recompute from currently authorized deferred tools so revoked tools are NEVER returned!
              const currentDeferred = partitionAuthorizedTools(api.tools.getAuthorizedTools())
                .deferredEntries
                .filter((entry) => !api.tools.getActiveTools().some((a) => a.name === entry.name));

              const matches = searchDeferredCatalog(query, currentDeferred, limit);
              if (matches.length === 0) {
                const alreadyActive = api.tools
                  .getActiveTools()
                  .filter((t) => query.trim() && t.name.toLowerCase().includes(query.trim().toLowerCase()))
                  .map((t) => t.name);
                if (alreadyActive.length > 0) {
                  return {
                    content: [
                      {
                        type: 'text',
                        text: `以下匹配工具已在当前步骤可用，可直接调用：${alreadyActive.join(', ')}`,
                      },
                    ],
                    details: undefined,
                  };
                }
                return {
                  content: [
                    {
                      type: 'text',
                      text: `未在当前授权范围找到匹配 "${query}" 的延迟工具（剩余可发现工具数: ${currentDeferred.length}）。请更换英文/中文关键字重试。`,
                    },
                  ],
                  details: undefined,
                };
              }

              const names = matches.map((m) => m.entry.name);
              const unlocked = api.tools.unlockTools(names);
              api.events.emitPluginEvent('tool_search_unlocked', {
                unlocked_count: unlocked.length,
                tools: unlocked,
              });

              const lines = matches.map(
                (m) => `- ${m.entry.name} [${m.entry.category}]: ${m.entry.summary}`,
              );
              return {
                content: [
                  {
                    type: 'text',
                    text: `已解锁 ${unlocked.length} 个授权工具（下一步将自动声明完整 Schema，可直接调用）：\n${lines.join('\n')}`,
                  },
                ],
                details: undefined,
              };
            },
          };

          api.tools.registerTool(searchTool);
          const split = partitionAuthorizedTools(api.tools.getAuthorizedTools());
          // Always include ToolSearch itself in initial Core tools when active, respecting core_tool_limit.
          const nonSearchCore = split.coreNames.filter((n) => n !== TOOL_SEARCH_TOOL_NAME).slice(0, Math.max(1, coreLimit - 1));
          const initialCore = [...nonSearchCore, TOOL_SEARCH_TOOL_NAME];
          api.tools.setInitialActiveToolNames(initialCore);

          const activeSet = new Set(initialCore);
          const deferredEntries = [
            ...split.deferredEntries,
            ...split.coreNames
              .filter((n) => !activeSet.has(n))
              .map((n) => ({ name: n, shortName: n.replace(/^mcp__kubea__/, ''), category: 'general', tags: [n.toLowerCase()], summary: n })),
          ];
          const indexText = buildCompactDeferredIndex(deferredEntries, maxIndexChars);
          if (indexText) {
            api.tools.appendSystemPromptSection(indexText);
          }
        },
      };
    },
  };
}

export {
  TOOL_SEARCH_MANIFEST,
  partitionAuthorizedTools,
  buildCompactDeferredIndex,
  searchDeferredCatalog,
};
