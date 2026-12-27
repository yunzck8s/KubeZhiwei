/** Fixed per-image token estimate (~1600 tokens) so base64 payloads never distort context budgets. */
export const IMAGE_BLOCK_TOKEN_ESTIMATE = 1600;
export const IMAGE_BLOCK_EQUIV_CHARS = IMAGE_BLOCK_TOKEN_ESTIMATE * 3.5;

export function countImageBlocks(content: unknown): number {
  if (!Array.isArray(content)) return 0;
  let count = 0;
  for (const b of content as Array<{ type?: string } | null | undefined>) {
    if (b?.type === 'image') count += 1;
  }
  return count;
}

export function estimateContentChars(content: unknown): number {
  if (typeof content === 'string') return content.length;
  if (Array.isArray(content)) {
    let total = 0;
    for (const block of content as Array<{ type?: string } | null | undefined>) {
      if (block?.type === 'image') {
        total += IMAGE_BLOCK_EQUIV_CHARS;
      } else {
        total += JSON.stringify(block ?? '').length;
      }
    }
    return total;
  }
  return JSON.stringify(content ?? '').length;
}
