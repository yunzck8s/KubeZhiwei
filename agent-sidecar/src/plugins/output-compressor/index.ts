import type { AgentTool, AgentToolResult } from '@earendil-works/pi-agent-core';
import { unsafe } from '@earendil-works/pi-schema';
import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import { MAX_RECALL_BYTES } from '../../extensions/storage.ts';
import { OUTPUT_COMPRESSOR_MANIFEST } from './manifest.ts';
import {
  DEFAULT_L0_MAX_BYTES,
  compressOutputL0,
  detectUpstreamTruncation,
  stripAnsi,
} from './rtkFold.ts';

export const RECALL_ARCHIVED_TOOL_NAME = 'recall_archived_output';

const L0_TARGET_TOOLS = new Set(['Bash', 'Grep', 'Read', 'mcp__kubea__host_exec']);

export function isL0EligibleTool(toolName: string): boolean {
  if (L0_TARGET_TOOLS.has(toolName)) return true;
  if (toolName.startsWith('mcp__kubernetes__')) return true;
  if (toolName.startsWith('mcp__ext__')) return true;
  return false;
}

export function createOutputCompressorPluginFactory(): KubeaPluginFactory {
  return {
    manifest: OUTPUT_COMPRESSOR_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: OUTPUT_COMPRESSOR_MANIFEST,
        setup(api) {
          const cfg = api.config as {
            max_inline_bytes?: number;
            fold_repeats?: boolean;
            max_output_bytes?: number;
            min_compress_bytes?: number;
          };
          const rawMax = cfg.max_inline_bytes ?? cfg.max_output_bytes;
          const maxBytes = typeof rawMax === 'number' && rawMax >= 1024 ? Math.floor(rawMax) : DEFAULT_L0_MAX_BYTES;
          const foldRepeats = cfg.fold_repeats !== false;
          const minCompressBytes =
            typeof cfg.min_compress_bytes === 'number' && cfg.min_compress_bytes >= 256
              ? Math.floor(cfg.min_compress_bytes)
              : 4096;

          const recallTool: AgentTool<any> = {
            name: RECALL_ARCHIVED_TOOL_NAME,
            label: RECALL_ARCHIVED_TOOL_NAME,
            description:
              'Recall a bounded slice (<= 8 KiB) from a managed archived tool output by server-issued ref_id, optional keyword filter, and byte offset.',
            parameters: unsafe({
              type: 'object',
              properties: {
                ref_id: { type: 'string', description: 'Server-issued archive reference ID (never a filesystem path)' },
                keyword: { type: 'string', description: 'Optional case-insensitive line filter keyword' },
                offset: { type: 'number', description: 'Byte offset into archived content (default 0)' },
                limit: { type: 'number', description: 'Max bytes to return (capped at 8192)' },
              },
              required: ['ref_id'],
            }),
            execute: async (
              _toolCallId: string,
              params: { ref_id: string; keyword?: string; offset?: number; limit?: number },
            ): Promise<AgentToolResult<undefined>> => {
              const res = await api.storage.recallOutput({
                refId: params.ref_id,
                keyword: params.keyword,
                offset: params.offset,
                limit: Math.min(MAX_RECALL_BYTES, params.limit ?? MAX_RECALL_BYTES),
              });
              if (!res.ok) {
                return {
                  content: [
                    {
                      type: 'text',
                      text: `ERROR: recall_archived_output failed (${res.status}): ${res.error ?? 'unavailable'}`,
                    },
                  ],
                  details: undefined,
                  isError: true,
                };
              }
              const meta = [
                `ref_id=${params.ref_id}`,
                `next_offset=${res.nextOffset ?? 0}`,
                `total_bytes=${res.totalBytes ?? 0}`,
                ...(res.sourceTruncated ? ['source_truncated=true'] : []),
              ].join(' | ');
              return {
                content: [
                  {
                    type: 'text',
                    text: `${res.text ?? ''}\n[recall_meta: ${meta}]`,
                  },
                ],
                details: undefined,
              };
            },
          };

          api.tools.registerTool(recallTool);

          api.context.transformToolResult(async (input) => {
            if (input.toolName === RECALL_ARCHIVED_TOOL_NAME) return undefined;
            const rawBytes = Buffer.byteLength(input.safeText, 'utf8');
            const hasAnsi = input.safeText !== stripAnsi(input.safeText);
            const eligible = isL0EligibleTool(input.toolName);
            const oversized = rawBytes > maxBytes;

            if (!eligible && !oversized && !hasAnsi) return undefined;
            if (!oversized && rawBytes < minCompressBytes && !hasAnsi) return undefined;

            const upstreamTruncated = input.sourceTruncated || detectUpstreamTruncation(input.safeText);
            const preview = compressOutputL0(input.safeText, {
              maxBytes,
              foldRepeats,
              sourceTruncated: upstreamTruncated,
            });
            if (!preview.changed) return undefined;

            let refId: string | undefined;
            let archivedBytes: number | undefined;
            let archiveFailed = false;

            // Archive full received output outside workspace whenever compression dropped content.
            if (preview.compressed && rawBytes >= minCompressBytes) {
              const archived = await api.storage.archiveOutput({
                sourceTool: input.toolName,
                content: stripAnsi(input.safeText),
                originalBytes: upstreamTruncated ? undefined : rawBytes,
                sourceTruncated: upstreamTruncated,
              });
              if (archived.ok && archived.refId) {
                refId = archived.refId;
                archivedBytes = archived.archivedBytes;
              } else {
                archiveFailed = true;
              }
            }

            const final = compressOutputL0(input.safeText, {
              maxBytes,
              foldRepeats,
              sourceTruncated: upstreamTruncated,
              refId,
              archivedBytes,
              archiveFailed,
            });

            if (refId || final.compressed) {
              api.events.emitPluginEvent('l0_output_compressed', {
                tool_name: input.toolName,
                received_bytes: rawBytes,
                compressed_bytes: Buffer.byteLength(final.text, 'utf8'),
                repetitions: final.repetitions,
                source_truncated: final.sourceTruncated,
                ...(refId ? { ref_id: refId } : {}),
                ...(archiveFailed ? { archive_failed: true } : {}),
              });
            }

            return {
              text: final.text,
              repetitions: final.repetitions,
              ...(refId ? { refId } : {}),
              ...(archivedBytes !== undefined ? { archivedBytes } : {}),
              ...(final.originalBytes !== undefined ? { originalBytes: final.originalBytes } : {}),
              sourceTruncated: final.sourceTruncated,
              ...(archiveFailed ? { archiveFailed: true } : {}),
            };
          }, 10);
        },
      };
    },
  };
}

export {
  OUTPUT_COMPRESSOR_MANIFEST,
  DEFAULT_L0_MAX_BYTES,
  stripAnsi,
  compressOutputL0,
  detectUpstreamTruncation,
};
