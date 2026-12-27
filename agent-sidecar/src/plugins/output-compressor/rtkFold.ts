import { clampUtf8Bytes } from '../../extensions/storage.ts';

export const DEFAULT_L0_MAX_BYTES = 16 * 1024;

// ANSI CSI / OSC / 2-byte escape sequence pattern
const ANSI_ESCAPE_RE = /(?:\u001b\[[0-9;?]*[ -/]*[@-~]|\u001b\][^\u0007\u001b]*(?:\u0007|\u001b\\)|\u001b[@-Z\\-_])/g;
const ISO_TS_RE = /\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\b/g;
const HEX_ID_RE = /\b[0-9a-f]{12,64}\b/gi;
const CRITICAL_LINE_RE = /\b(?:error|err|fatal|panic|oomkilled|crashloopbackoff|exception|traceback|denied|forbidden|timeout|timed out|refused|50[0-9]|429|403|401|exit code:\s*[1-9]\d*)\b/i;
const GREP_LINE_RE = /^([^\s:][^:\r\n]{0,200}):([1-9]\d*):(.*)$/;
const TIMESTAMP_PREFIX_RE = /^\d{4}-\d{2}-\d{2}(?:[T ]\d{2})?$/;

export function stripAnsi(text: string): string {
  return text.replace(ANSI_ESCAPE_RE, '');
}

export function detectUpstreamTruncation(text: string): boolean {
  if (!text) return false;
  if (/\.\.\.\s*\((?:output )?truncated at \d+\s*KiB\)/i.test(text)) return true;
  if (/"(?:truncated|source_truncated)"\s*:\s*true/i.test(text)) return true;
  if (/"is_complete"\s*:\s*false/i.test(text)) return true;
  return false;
}

function normalizeForRepeatKey(line: string): string {
  return line.replace(ISO_TS_RE, '<TS>').replace(HEX_ID_RE, '<HEX>').trim();
}

export interface FoldResult {
  text: string;
  repetitions: number;
  originalLines: number;
  keptLines: number;
}

/**
 * Collapse consecutive identical or timestamp-only-varying lines while preserving the first occurrence,
 * exact repeat count, and critical error/status lines.
 */
export function foldRepeatedLines(text: string): FoldResult {
  const lines = text.split(/\r?\n/);
  if (lines.length <= 2) {
    return { text, repetitions: 0, originalLines: lines.length, keptLines: lines.length };
  }
  const out: string[] = [];
  let repetitions = 0;
  let prevKey = '';
  let runCount = 0;
  let lastRunLine = '';

  const flushRun = () => {
    if (runCount > 1) {
      repetitions += runCount - 1;
      out.push(`  ... (repeated ${runCount} times; last: ${lastRunLine.slice(0, 160)})`);
    }
    runCount = 0;
    lastRunLine = '';
  };

  for (const line of lines) {
    const key = normalizeForRepeatKey(line);
    if (key && key === prevKey && !CRITICAL_LINE_RE.test(line)) {
      runCount += 1;
      lastRunLine = line;
      continue;
    }
    flushRun();
    out.push(line);
    prevKey = key;
    runCount = 1;
    lastRunLine = line;
  }
  flushRun();

  return {
    text: out.join('\n'),
    repetitions,
    originalLines: lines.length,
    keptLines: out.length,
  };
}

/**
 * Group standard `file:line:content` grep output by file path when >= 6 lines match grep format.
 */
export function groupGrepOutput(text: string): { text: string; grouped: boolean } {
  const lines = text.split(/\r?\n/).filter((l) => l.length > 0);
  if (lines.length < 6) return { text, grouped: false };
  const byFile = new Map<string, string[]>();
  const unmatched: string[] = [];
  let matched = 0;
  for (const line of lines) {
    const m = GREP_LINE_RE.exec(line);
    if (!m || TIMESTAMP_PREFIX_RE.test(m[1]) || !/[./\\]/.test(m[1])) {
      unmatched.push(line);
      continue;
    }
    matched += 1;
    const file = m[1];
    const list = byFile.get(file) ?? [];
    list.push(`L${m[2]}: ${m[3].trim()}`);
    byFile.set(file, list);
  }
  if (matched < Math.ceil(lines.length * 0.75) || byFile.size === 0) {
    return { text, grouped: false };
  }
  const out: string[] = [];
  for (const [file, items] of byFile) {
    out.push(`${file} (${items.length} matches):`);
    const preview = items.length > 12 ? [...items.slice(0, 8), `  ... (${items.length - 10} more matches)`, ...items.slice(-2)] : items;
    for (const item of preview) out.push(`  ${item}`);
  }
  for (const extra of unmatched.slice(0, 12)) {
    out.push(extra);
  }
  return { text: out.join('\n'), grouped: true };
}

const PRESERVED_JSON_META_KEYS = [
  'truncated',
  'source_truncated',
  'shown',
  'total',
  'omitted',
  'is_complete',
  'selection',
  'generated_at',
  'window',
  'error',
  'status',
  'cluster',
  'namespace',
];

/**
 * Compact oversized JSON outputs while preserving structural validity and KubeZhiwei evidence metadata.
 */
export function compressJsonPreservingStructure(text: string, maxBytes: number): { text: string; compressed: boolean } {
  const trimmed = text.trim();
  if (!trimmed.startsWith('{') && !trimmed.startsWith('[')) {
    return { text, compressed: false };
  }
  if (Buffer.byteLength(trimmed, 'utf8') <= maxBytes) {
    return { text, compressed: false };
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch {
    return { text, compressed: false };
  }

  const shrinkArray = (arr: unknown[], headCount = 5, tailCount = 3): unknown => {
    if (arr.length <= headCount + tailCount) return arr;
    return {
      _l0_sampled: true,
      total_items: arr.length,
      head: arr.slice(0, headCount),
      tail: arr.slice(-tailCount),
      omitted_items: arr.length - headCount - tailCount,
    };
  };

  let compacted: unknown;
  if (Array.isArray(parsed)) {
    compacted = shrinkArray(parsed, 5, 3);
  } else if (parsed && typeof parsed === 'object') {
    const rec = parsed as Record<string, unknown>;
    const out: Record<string, unknown> = {};
    for (const key of PRESERVED_JSON_META_KEYS) {
      if (Object.prototype.hasOwnProperty.call(rec, key)) {
        out[key] = rec[key];
      }
    }
    for (const [k, v] of Object.entries(rec)) {
      if (Object.prototype.hasOwnProperty.call(out, k)) continue;
      if (Array.isArray(v)) {
        out[k] = shrinkArray(v, 4, 2);
      } else if (typeof v === 'string' && v.length > 1024) {
        out[k] = `${v.slice(0, 512)}\n...(omitted ${v.length - 768} chars)...\n${v.slice(-256)}`;
      } else {
        out[k] = v;
      }
    }
    out._l0_compressed = true;
    compacted = out;
  } else {
    return { text, compressed: false };
  }

  const serialized = JSON.stringify(compacted);
  if (Buffer.byteLength(serialized, 'utf8') <= maxBytes) {
    return { text: serialized, compressed: true };
  }
  // If still above budget, keep essential metadata + head/tail preview safely.
  if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
    const rec = parsed as Record<string, unknown>;
    const minimal: Record<string, unknown> = { _l0_compressed: true };
    for (const key of PRESERVED_JSON_META_KEYS) {
      if (Object.prototype.hasOwnProperty.call(rec, key)) minimal[key] = rec[key];
    }
    minimal.preview = clampUtf8Bytes(serialized, Math.max(512, maxBytes - 512)).text;
    return { text: JSON.stringify(minimal), compressed: true };
  }
  return { text: serialized, compressed: true };
}

export interface L0TransformOptions {
  maxBytes?: number;
  foldRepeats?: boolean;
  sourceTruncated?: boolean;
  refId?: string;
  archivedBytes?: number;
  archiveFailed?: boolean;
}

export interface L0TransformOutcome {
  text: string;
  changed: boolean;
  compressed: boolean;
  repetitions: number;
  sourceTruncated: boolean;
  receivedBytes: number;
  originalBytes?: number;
}

export function buildL0MetadataFooter(opts: {
  sourceTruncated: boolean;
  receivedBytes: number;
  originalBytes?: number;
  refId?: string;
  archivedBytes?: number;
  archiveFailed?: boolean;
  repetitions?: number;
}): string {
  const parts: string[] = [];
  if (opts.sourceTruncated) parts.push('source_truncated=true');
  if (opts.originalBytes !== undefined) parts.push(`original_bytes=${opts.originalBytes}`);
  else parts.push(`received_bytes=${opts.receivedBytes}`);
  if (opts.repetitions && opts.repetitions > 0) parts.push(`folded_repeats=${opts.repetitions}`);
  if (opts.refId) {
    parts.push(`archived_bytes=${opts.archivedBytes ?? opts.receivedBytes}`);
    parts.push(`ref_id=${opts.refId}`);
    parts.push('可使用 recall_archived_output({ref_id}) 按关键字或偏移精确回查');
  } else if (opts.archiveFailed) {
    parts.push('archive_status=failed(归档失败，无法回查原文，仅展示有界安全视图)');
  }
  return `\n[L0 输出摘要: ${parts.join(' | ')}]`;
}

/**
 * Pure L0 compression pipeline: strip ANSI -> JSON-aware or grep/repeat folding ->
 * head+error+tail bounded view strictly within `maxBytes` (default 16 KiB).
 */
export function compressOutputL0(rawText: string, opts: L0TransformOptions = {}): L0TransformOutcome {
  const maxBytes = Math.max(1024, opts.maxBytes ?? DEFAULT_L0_MAX_BYTES);
  const receivedBytes = Buffer.byteLength(rawText, 'utf8');
  const sourceTruncated = Boolean(opts.sourceTruncated) || detectUpstreamTruncation(rawText);
  // If upstream already truncated, total original bytes are UNKNOWN — never fabricate them!
  const originalBytes = sourceTruncated ? undefined : receivedBytes;

  const cleaned = stripAnsi(rawText);
  let working = cleaned;
  let repetitions = 0;

  const jsonTry = compressJsonPreservingStructure(working, maxBytes - 256);
  if (jsonTry.compressed) {
    working = jsonTry.text;
  } else {
    const grepTry = groupGrepOutput(working);
    if (grepTry.grouped) {
      working = grepTry.text;
    } else if (opts.foldRepeats !== false) {
      const folded = foldRepeatedLines(working);
      working = folded.text;
      repetitions = folded.repetitions;
    }
  }

  const footer = buildL0MetadataFooter({
    sourceTruncated,
    receivedBytes,
    originalBytes,
    refId: opts.refId,
    archivedBytes: opts.archivedBytes,
    archiveFailed: opts.archiveFailed,
    repetitions,
  });
  const footerBytes = Buffer.byteLength(footer, 'utf8');
  const bodyBudget = Math.max(512, maxBytes - footerBytes - 64);

  const workingBytes = Buffer.byteLength(working, 'utf8');
  let compressed = working !== cleaned || workingBytes > maxBytes;
  if (workingBytes > bodyBudget) {
    compressed = true;
    // Preserve head, critical error lines from middle, and tail cleanly within byte budget.
    const headBudget = Math.floor(bodyBudget * 0.45);
    const tailBudget = Math.floor(bodyBudget * 0.35);
    const midBudget = Math.max(256, bodyBudget - headBudget - tailBudget - 96);

    const headPart = clampUtf8Bytes(working, headBudget).text;
    const allLines = working.split(/\r?\n/);
    const criticalLines = allLines
      .filter((l) => CRITICAL_LINE_RE.test(l) && !headPart.includes(l))
      .slice(0, 12);
    const midErrors = criticalLines.length > 0
      ? `\n--- [保留关键报错行 (${criticalLines.length})] ---\n${clampUtf8Bytes(criticalLines.join('\n'), midBudget).text}\n`
      : '\n--- [中间输出已折叠] ---\n';
    const tailRaw = working.slice(Math.max(0, working.length - tailBudget * 2));
    const tailBuf = Buffer.from(tailRaw, 'utf8');
    let tailStart = Math.max(0, tailBuf.length - tailBudget);
    while (tailStart < tailBuf.length && (tailBuf[tailStart] & 0xc0) === 0x80) {
      tailStart += 1;
    }
    const tailPart = tailBuf.subarray(tailStart).toString('utf8');
    working = `${headPart}${midErrors}${tailPart}`;
  }

  const needsFooter = compressed || Boolean(opts.refId) || Boolean(opts.archiveFailed) || sourceTruncated;
  const finalRaw = needsFooter ? `${working}${footer}` : working;
  const finalClamped = clampUtf8Bytes(finalRaw, maxBytes);

  return {
    text: finalClamped.text,
    changed: finalClamped.text !== rawText,
    compressed,
    repetitions,
    sourceTruncated,
    receivedBytes,
    originalBytes,
  };
}
