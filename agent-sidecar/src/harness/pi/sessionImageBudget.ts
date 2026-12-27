import type { PiSessionEntry } from './sessionStore.ts';
import { computeStablePayloadSha256 } from './sessionTree.ts';

/** Keep space for the HTTP envelope or, in a local transcript, subsequent text and terminal entries. */
export const STEP_COMMIT_PERSIST_SOFT_LIMIT_BYTES = Math.floor(3.5 * 1024 * 1024);
const omittedImage = {
  type: 'text',
  text: '[图片数据已省略持久化以符合存储上限，原图仍保留在当前会话工作区，需要时可再次用 Read 读取]',
};
const omittedBytes = Buffer.byteLength(JSON.stringify(omittedImage));

/** Drop the largest images first, without altering the live messages or already-written entries. */
export function fitPersistedImages(
  entries: PiSessionEntry[],
  budget = STEP_COMMIT_PERSIST_SOFT_LIMIT_BYTES,
): PiSessionEntry[] {
  const candidates: Array<{ entryIdx: number; blockIdx: number; block: unknown }> = [];
  for (const [entryIdx, e] of entries.entries()) {
    if (e.entry_type !== 'message') continue;
    const content = (e.payload as { content?: unknown } | null)?.content;
    if (!Array.isArray(content)) continue;
    for (const [blockIdx, block] of content.entries()) {
      if (block?.type === 'image' && typeof block.data === 'string' && block.data.length > 0) {
        candidates.push({ entryIdx, blockIdx, block });
      }
    }
  }
  if (!candidates.length) return entries;
  let excess = Buffer.byteLength(JSON.stringify(entries)) - budget;
  if (excess <= 0) return entries;
  const out = [...entries];
  const sizes = candidates.map(({ entryIdx, blockIdx, block }) => ({
    entryIdx, blockIdx, bytes: Buffer.byteLength(JSON.stringify(block)),
  }));
  for (const { entryIdx, blockIdx, bytes } of sizes.sort((a, b) => b.bytes - a.bytes)) {
    if (bytes <= omittedBytes) break;
    const original = entries[entryIdx];
    if (out[entryIdx] === original) {
      const payload = original.payload as Record<string, unknown> & { content: unknown[] };
      // Both digests have fixed width. Calculate the final persisted digest once after all replacements.
      const sourceDigest = computeStablePayloadSha256('message', payload);
      const copy = {
        ...payload,
        content: [...payload.content],
        _kubea_image_source_sha256: sourceDigest,
        _kubea_payload_sha256: sourceDigest,
      };
      const overhead = Buffer.byteLength(JSON.stringify({ ...copy, content: [] }))
        - Buffer.byteLength(JSON.stringify({ ...payload, content: [] }));
      if (bytes <= omittedBytes + overhead) continue;
      excess += overhead;
      out[entryIdx] = { ...original, payload: copy };
    }
    const payload = out[entryIdx].payload as { content: unknown[] };
    payload.content[blockIdx] = { ...omittedImage };
    excess -= bytes - omittedBytes;
    if (excess <= 0) break;
  }
  for (const [i, e] of out.entries()) {
    if (e === entries[i]) continue;
    const payload = e.payload as Record<string, unknown>;
    payload._kubea_payload_sha256 = computeStablePayloadSha256('message', payload);
  }
  return out;
}
