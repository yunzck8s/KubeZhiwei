import type { AgentEvent } from '@earendil-works/pi-agent-core';
import { extractPartialWriteFields } from '../../bashGuard.ts';
import { WRITE_PATH_TOOLS, normalizeWorkspaceRelPath } from '../../interactiveTools.ts';
import { createThreadOutputRouter } from '../../thinking.ts';
import { createStepUsageTracker } from '../../turnGuards.ts';
import { TurnUsageTracker, type ContextUsagePayload } from '../../usage.ts';
import { isMemoryTool } from '../../remediationPermissions.ts';
import { toolPreview } from '../historyFormat.ts';
import type { SseEmitter } from '../types.ts';
import { readHttpStatus } from './models.ts';

function piUsageToAnthropic(raw: unknown): {
  input_tokens: number;
  cache_read_input_tokens: number;
  cache_creation_input_tokens: number;
  output_tokens: number;
} {
  const u = (raw ?? {}) as {
    input?: number;
    output?: number;
    cacheRead?: number;
    cacheWrite?: number;
  };
  return {
    input_tokens: u.input ?? 0,
    cache_read_input_tokens: u.cacheRead ?? 0,
    cache_creation_input_tokens: u.cacheWrite ?? 0,
    output_tokens: u.output ?? 0,
  };
}

function extractResultText(result: unknown): string {
  if (!result || typeof result !== 'object') return String(result ?? '');
  const content = (result as { content?: unknown }).content;
  if (Array.isArray(content)) {
    const text = content
      .map((c: { type?: string; text?: string }) => (c?.type === 'text' ? (c.text ?? '') : ''))
      .join('');
    if (text) return text;
    if (content.some((c: { type?: string }) => c?.type === 'image')) return '[图片内容]';
    return '';
  }
  return typeof content === 'string' ? content : JSON.stringify(result);
}

export interface StreamMapperOptions {
  emit: SseEmitter;
  sessionId: string;
  sdkSessionId: string;
  turnId?: string;
  model: string;
  contextWindow?: number;
  workspaceCwd: string;
  sidecarUrl?: string;
  sidecarPod?: string;
  startedAt?: number;
  thinkingDisplay?: 'summarized' | 'omitted';
  getApiDurationMs?: () => number;
}

/**
 * Maps Pi AgentEvent lifecycle events onto all 15 Sidecar SSE events + `queue_update`,
 * preserving exact frontend contracts (`tool_input_delta`, `thinking_delta`, `step_usage`,
 * `context_usage`, `TTFT`/`decode_duration_ms`/`tokens_per_sec`, `max_turns_paused`, etc.).
 */
export function createPiStreamMapper(opts: StreamMapperOptions) {
  const omitThinking = opts.thinkingDisplay === 'omitted';
  const outputRouter = createThreadOutputRouter((e) => {
    if (omitThinking && e.event === 'thinking_delta') return;
    opts.emit(e);
  });
  const stepUsageTracker = createStepUsageTracker();
  const usageTracker = new TurnUsageTracker({
    model: opts.model,
    contextWindow: opts.contextWindow,
    startedAt: opts.startedAt ?? Date.now(),
  });
  const writeBuffers = new Map<number, { id: string; name: string; jsonBuf: string; lastEmittedLen: number }>();
  const runningToolIds = new Set<string>();
  let numTurns = 0;
  let lastErrorMessage = '';
  let lastErrorStatus: number | undefined;

  const emitWriteDelta = (
    toolUseId: string,
    name: string,
    fields: { filePath?: string; content?: string; oldString?: string; newString?: string },
  ): boolean => {
    const relPath = fields.filePath ? normalizeWorkspaceRelPath(fields.filePath, opts.workspaceCwd) : '';
    if (!relPath || (fields.content === undefined && fields.newString === undefined)) return false;
    opts.emit({
      event: 'tool_input_delta',
      data: {
        tool_use_id: toolUseId,
        name,
        file_path: relPath,
        ...(fields.content !== undefined ? { content: fields.content } : {}),
        ...(fields.oldString !== undefined ? { old_string: fields.oldString } : {}),
        ...(fields.newString !== undefined ? { new_string: fields.newString } : {}),
        parent_id: null,
      },
    });
    return true;
  };

  return {
    getUsageTracker: () => usageTracker,
    getRunningToolCount: () => runningToolIds.size,
    getNumTurns: () => numTurns,
    getLastError: () => lastErrorMessage,
    getLastErrorStatus: () => lastErrorStatus,

    onCompactBoundary(meta: { pre_tokens?: number; post_tokens?: number }): ContextUsagePayload | null {
      const cu = usageTracker.onCompactBoundary(meta);
      if (cu) {
        opts.emit({ event: 'context_usage', data: cu });
      }
      return cu;
    },

    emitInit(): void {
      opts.emit({
        event: 'init',
        data: {
          sdk_session_id: opts.sdkSessionId,
          session_id: opts.sessionId,
          ...(opts.turnId ? { turn_id: opts.turnId } : {}),
          ...(opts.sidecarUrl ? { sidecar_url: opts.sidecarUrl } : {}),
          ...(opts.sidecarPod ? { sidecar_pod: opts.sidecarPod } : {}),
        },
      });
    },

    emitQueueUpdate(steering: readonly string[], followUp: readonly string[], consumed?: string): void {
      opts.emit({
        event: 'queue_update',
        data: {
          steering: [...steering],
          follow_up: [...followUp],
          ...(consumed ? { consumed, turn_id: opts.turnId } : {}),
        },
      });
    },

    handleEvent(ev: AgentEvent): void {
      switch (ev.type) {
        case 'turn_start':
          numTurns++;
          break;

        case 'message_start': {
          const msg = ev.message as { role?: string; responseId?: string; usage?: unknown };
          if (msg.role === 'assistant') {
            outputRouter.onMessageStart(null);
            const usage = piUsageToAnthropic(msg.usage);
            stepUsageTracker.onMessageStart(null, usage);
            usageTracker.onMessageStart({ id: msg.responseId, usage });
          }
          break;
        }

        case 'message_update': {
          const ame = ev.assistantMessageEvent;
          if (ame.type === 'text_delta' && ame.delta) {
            usageTracker.onOutputDelta();
            outputRouter.onTextDelta(null, ame.contentIndex, ame.delta);
          } else if (ame.type === 'thinking_delta' && ame.delta) {
            usageTracker.onOutputDelta();
            outputRouter.onThinkingDelta(null, ame.contentIndex, ame.delta);
          } else if (ame.type === 'toolcall_start') {
            usageTracker.onOutputDelta();
            const partialContent = ame.partial?.content?.[ame.contentIndex] as
              | { type?: string; id?: string; name?: string }
              | undefined;
            if (partialContent?.type === 'toolCall' && partialContent.id && partialContent.name && WRITE_PATH_TOOLS.has(partialContent.name)) {
              writeBuffers.set(ame.contentIndex, {
                id: partialContent.id,
                name: partialContent.name,
                jsonBuf: '',
                lastEmittedLen: 0,
              });
            }
          } else if (ame.type === 'toolcall_delta') {
            usageTracker.onOutputDelta();
            const wb = writeBuffers.get(ame.contentIndex);
            if (wb && ame.delta) {
              wb.jsonBuf += ame.delta;
              if (wb.jsonBuf.length - wb.lastEmittedLen >= 32) {
                const parsed = extractPartialWriteFields(wb.jsonBuf);
                if (emitWriteDelta(wb.id, wb.name, parsed)) {
                  wb.lastEmittedLen = wb.jsonBuf.length;
                }
              }
            }
          } else if (ame.type === 'toolcall_end') {
            const wb = writeBuffers.get(ame.contentIndex);
            if (wb) {
              writeBuffers.delete(ame.contentIndex);
              const parsed = extractPartialWriteFields(wb.jsonBuf);
              emitWriteDelta(wb.id, wb.name, parsed);
            }
            const tc = ame.toolCall;
            if (tc && WRITE_PATH_TOOLS.has(tc.name)) {
              const args = (tc.arguments ?? {}) as {
                file_path?: string;
                content?: string;
                old_string?: string;
                new_string?: string;
                edits?: Array<{ old_string?: string; new_string?: string }>;
              };
              const joinEdits = (k: 'old_string' | 'new_string') =>
                Array.isArray(args.edits) && args.edits.length > 0
                  ? args.edits.map((e) => e[k] ?? '').join('\n\n---\n\n')
                  : undefined;
              emitWriteDelta(tc.id, tc.name, {
                filePath: args.file_path,
                content: args.content,
                oldString: args.old_string ?? joinEdits('old_string'),
                newString: args.new_string ?? joinEdits('new_string'),
              });
            }
          }
          break;
        }

        case 'message_end': {
          const msg = ev.message as {
            role?: string;
            responseId?: string;
            usage?: unknown;
            stopReason?: string;
            errorMessage?: string;
            content?: Array<{ type?: string; text?: string; thinking?: string }>;
          };
          if (msg.role !== 'assistant') break;
          if (msg.stopReason === 'error') {
            if (msg.errorMessage) lastErrorMessage = msg.errorMessage;
            lastErrorStatus = readHttpStatus(msg);
          } else {
            lastErrorMessage = '';
            lastErrorStatus = undefined;
            if (msg.errorMessage) lastErrorMessage = msg.errorMessage;
          }
          const usage = piUsageToAnthropic(msg.usage);
          stepUsageTracker.onMessageDelta(null, usage);
          usageTracker.onAssistantMessage({ id: msg.responseId, usage });
          usageTracker.onMessageStop();
          if (Array.isArray(msg.content)) {
            outputRouter.consumeAssistantFallback(null, msg.content);
          }
          outputRouter.flush(null);
          opts.emit({ event: 'step_usage', data: stepUsageTracker.onMessageStop(null) });
          const cu = usageTracker.buildStreamContextUsage();
          if (cu) opts.emit({ event: 'context_usage', data: cu });
          break;
        }

        case 'tool_execution_start': {
          if (ev.toolName === 'TodoWrite') break;
          runningToolIds.add(ev.toolCallId);
          const subInput =
            ev.toolName === 'Agent' || ev.toolName === 'Task'
              ? (ev.args as { subagent_type?: string; description?: string } | undefined)
              : null;
          opts.emit({
            event: 'tool_call_start',
            data: {
              id: ev.toolCallId,
              name: ev.toolName,
              input: isMemoryTool(ev.toolName) ? {} : ev.args ?? {},
              parent_id: null,
              ...(subInput
                ? {
                    subagent_type: subInput.subagent_type ?? null,
                    description: subInput.description ?? null,
                  }
                : {}),
            },
          });
          break;
        }

        case 'tool_execution_end': {
          if (ev.toolName === 'TodoWrite') break;
          runningToolIds.delete(ev.toolCallId);
          const text = isMemoryTool(ev.toolName) ? '' : extractResultText(ev.result);
          opts.emit({
            event: 'tool_call_result',
            data: {
              tool_use_id: ev.toolCallId,
              is_error: Boolean(ev.isError),
              parent_id: null,
              ...toolPreview(text),
            },
          });
          break;
        }

        default:
          break;
      }
    },

    emitDone(durationMs: number): void {
      const cu = usageTracker.buildStreamContextUsage();
      if (cu) opts.emit({ event: 'context_usage', data: cu });
      const finalUsage = usageTracker.buildFinalUsage(null);
      const apiDurationMs = opts.getApiDurationMs ? Math.max(0, Math.round(opts.getApiDurationMs())) : durationMs;
      const timing = usageTracker.buildDoneTimingMetrics({ duration_api_ms: apiDurationMs }, finalUsage.output_tokens);
      opts.emit({
        event: 'done',
        data: {
          usage: finalUsage,
          context_usage: cu,
          total_cost_usd: 0,
          num_turns: numTurns,
          duration_ms: durationMs,
          ...timing,
        },
      });
    },

    emitMaxTurnsPaused(durationMs: number, maxTurns: number): void {
      const cu = usageTracker.buildStreamContextUsage();
      if (cu) opts.emit({ event: 'context_usage', data: cu });
      const finalUsage = usageTracker.buildFinalUsage(null);
      opts.emit({
        event: 'max_turns_paused',
        data: {
          sdk_session_id: opts.sdkSessionId,
          num_turns: numTurns,
          max_turns: maxTurns,
          usage: finalUsage,
          context_usage: cu,
          duration_ms: durationMs,
        },
      });
    },

    emitError(code: string, message: string): void {
      const cu = usageTracker.buildStreamContextUsage();
      if (cu) opts.emit({ event: 'context_usage', data: cu });
      opts.emit({ event: 'error', data: { code, message } });
    },
  };
}
