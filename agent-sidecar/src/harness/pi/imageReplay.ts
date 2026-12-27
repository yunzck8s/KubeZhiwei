import { createHash } from 'node:crypto';
import type { AgentMessage } from '@earendil-works/pi-agent-core';
import type { Context } from '@earendil-works/pi-ai';
import type { TurnTerminalPayload } from '../types.ts';
import { isIncompleteImage } from './imageIntegrity.ts';
import { INLINE_IMAGE_NOTE, MAX_IMAGE_RAW_BYTES } from './readFileMedia.ts';
import { isSyntheticToolSystemPayload, restoreAgentMessageFromPayload, type PiSessionEntry } from './sessionStore.ts';

function imageKey(data: string): string {
  return createHash('sha256').update(data).digest('hex');
}

/** Resolve provider indexes against its serialized messages, since SDKs can merge or insert turns. */
export function rejectedImageHashes(context: Context, reason: string, wireMessages: unknown): string[] {
  const path = reason.replace(/\[(\d+)\]/g, '.$1').match(/\bmessages\.(\d+)\.content\.(\d+)(?:\.content\.(\d+))?\b/);
  if (path && Array.isArray(wireMessages)) {
    const outer = wireMessages[Number(path[1])]?.content?.[Number(path[2])];
    // Anthropic nests Read images in a tool_result. Some errors name only the enclosing result.
    const blocks = outer?.type === 'tool_result' && Array.isArray(outer.content)
      ? (path[3] === undefined ? outer.content : [outer.content[Number(path[3])]])
      : [outer];
    const hashes: string[] = [];
    for (const block of blocks) {
      const url = block?.image_url?.url;
      const data = block?.type === 'image' ? block.source?.data : (typeof url === 'string' && url.split(';base64,')[1]);
      if (typeof data === 'string' && data) hashes.push(imageKey(data));
    }
    if (hashes.length) return hashes;
  }
  // The failing image may be in any earlier turn. Without an index we can only
  // identify the rejected request, not its individual bad image.
  const rejected = new Set<string>();
  for (const m of context.messages) {
    if ((m.role !== 'user' && m.role !== 'toolResult') || !Array.isArray(m.content)) continue;
    for (const b of m.content) {
      if (b?.type === 'image' && typeof b.data === 'string') rejected.add(imageKey(b.data));
    }
  }
  return [...rejected];
}

function restoreImages(message: AgentMessage, rejected: Set<string>): AgentMessage {
  if ((message.role !== 'user' && message.role !== 'toolResult') || !Array.isArray(message.content)) return message;
  const original = message.content;
  if (!original.some(b => b?.type === 'image')) return message;
  const content = original.map(b => {
    if (b?.type !== 'image') return b;
    if (typeof b.data !== 'string' || !b.data || b.data.length > 4 * Math.ceil(MAX_IMAGE_RAW_BYTES / 3)
        || isIncompleteImage(Buffer.from(b.data, 'base64'), b.mimeType)) {
      return { type: 'text' as const, text: '[历史图片不完整或无效，已跳过。请以本轮附件为准。]' };
    }
    if (rejected.size && rejected.has(imageKey(b.data))) {
      return { type: 'text' as const, text: '[此前含图请求被拒，已跳过相关历史图片。请以本轮附件为准，如需查看旧图请重新上传。]' };
    }
    return b;
  });
  if (content.every((b, i) => b === original[i])) return message;
  return { ...message, content: content.map(b => b?.type === 'text' ? { ...b, text: b.text.replaceAll(INLINE_IMAGE_NOTE, '') } : b) };
}

/** Replay only the active branch. Walking backwards keeps a rejection from suppressing
 * an explicit re-upload in a later turn. Never rewrite the persisted transcript. */
export function restoreVisionHistory(entries: readonly PiSessionEntry[], model: { api: string; name: string }): AgentMessage[] {
  const messages: AgentMessage[] = [];
  const rejected = new Set<string>();
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i];
    if (e.entry_type === 'turn_terminal') {
      const marker = (e.payload as TurnTerminalPayload | null)?.rejected_images;
      if (marker?.api === model.api && marker.model === model.name && Array.isArray(marker.hashes)) {
        for (const key of marker.hashes) rejected.add(key);
      }
    } else if (e.entry_type === 'message' && e.payload && !isSyntheticToolSystemPayload(e.payload)) {
      messages.push(restoreImages(restoreAgentMessageFromPayload(e.payload) as AgentMessage, rejected));
    }
  }
  return messages.reverse();
}
