import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import { buildDeterministicCompactSummary } from './deterministicCompact.ts';
import { CONTEXT_MANAGER_MANIFEST } from './manifest.ts';
import { pruneContextMessagesL1, type PruneDecision } from './pruner.ts';

export function createContextManagerPluginFactory(
  onPruneDecision?: (decision: PruneDecision) => void,
): KubeaPluginFactory {
  return {
    manifest: CONTEXT_MANAGER_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: CONTEXT_MANAGER_MANIFEST,
        setup(api) {
          const cfg = api.config as {
            protect_recent_steps?: number;
            min_prune_chars?: number;
            overflow_ratio?: number;
            expected_remaining_turns?: number;
          };

          // L1 cache-aware pruning runs BEFORE L2 compaction (priority 20).
          api.context.transformContext(async (input) => {
            const pruned = await pruneContextMessagesL1(input.messages, {
              contextWindow: input.contextWindow,
              protectRecentSteps: cfg.protect_recent_steps,
              minPruneChars: cfg.min_prune_chars,
              overflowRatio: cfg.overflow_ratio,
              expectedRemainingTurns: cfg.expected_remaining_turns,
              lastRealInputTokens: input.lastRealInputTokens,
              cacheReadTokens: input.cacheReadTokens,
              archiveBeforePrune: async (toolName, content) => {
                const res = await api.storage.archiveOutput({
                  sourceTool: toolName,
                  content,
                  kind: 'l1_pruned_output',
                });
                return res.ok ? res.refId : undefined;
              },
            });

            onPruneDecision?.(pruned.decision);
            api.events.emit('prune_decision', pruned.decision as unknown as Record<string, unknown>);
            if (pruned.decision.triggered) {
              api.events.emitPluginEvent('prune_decision', pruned.decision as unknown as Record<string, unknown>);
            }

            return {
              messages: pruned.messages,
              prunedCount: pruned.decision.pruned_count,
            };
          }, 20);
        },
      };
    },
  };
}

export {
  CONTEXT_MANAGER_MANIFEST,
  pruneContextMessagesL1,
  buildDeterministicCompactSummary,
};
export type { PruneDecision };
