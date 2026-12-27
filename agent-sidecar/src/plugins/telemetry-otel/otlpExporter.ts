import { randomBytes } from 'node:crypto';

export interface ParsedTraceparent {
  version: string;
  traceId: string;
  parentSpanId: string;
  traceFlags: string;
}

const TRACEPARENT_RE = /^([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})$/i;
const ALL_ZERO_TRACE = '00000000000000000000000000000000';
const ALL_ZERO_SPAN = '0000000000000000';

export function parseTraceparent(raw?: string | null): ParsedTraceparent | null {
  if (typeof raw !== 'string') return null;
  const m = TRACEPARENT_RE.exec(raw.trim());
  if (!m) return null;
  const version = m[1].toLowerCase();
  const traceId = m[2].toLowerCase();
  const parentSpanId = m[3].toLowerCase();
  const traceFlags = m[4].toLowerCase();
  if (version === 'ff' || traceId === ALL_ZERO_TRACE || parentSpanId === ALL_ZERO_SPAN) {
    return null;
  }
  return { version, traceId, parentSpanId, traceFlags };
}

export function generateTraceId(): string {
  return randomBytes(16).toString('hex');
}

export function generateSpanId(): string {
  return randomBytes(8).toString('hex');
}

export function formatTraceparent(traceId: string, spanId: string, flags = '01'): string {
  return `00-${traceId.toLowerCase()}-${spanId.toLowerCase()}-${flags.toLowerCase()}`;
}

/**
 * Strict allowlist of safe telemetry attributes (Plan §8.2).
 * NEVER allows prompts, message content, tool args, headers, URLs with tokens, raw exceptions, or secrets.
 */
export const ALLOWED_TELEMETRY_ATTRS: ReadonlySet<string> = new Set([
  'span.name',
  'stage',
  'model',
  'protocol',
  'tool.name',
  'duration_ms',
  'tokens.input',
  'tokens.output',
  'tokens.cache_read',
  'tokens.cache_write',
  'error.code',
  'status',
  'session.kind',
  'subagent.type',
  'compacted',
  'pruned_count',
  'tool_search.unlocked_count',
  'service.name',
]);

const SECRET_SNIPPET_RE = /(?:bearer\s+\S+|sk-[a-z0-9_-]{8,}|eyJ[a-z0-9_-]+\.[a-z0-9_-]+|password|secret|token=)/i;

/** OTLP status.message is outside attributes. Accept stable codes only, never exception text. */
export function safeTelemetryCode(code: string): string {
  return /^[\w.-]{1,64}$/.test(code) && !SECRET_SNIPPET_RE.test(code) ? code : 'internal';
}

export function safeTelemetryName(name: string, fallback: string): string {
  return /^[\w.-]{1,128}$/.test(name) && !SECRET_SNIPPET_RE.test(name) ? name : fallback;
}

export function scrubTelemetryAttributes(
  raw: Record<string, string | number | boolean | undefined>,
): Record<string, string | number | boolean> {
  const out: Record<string, string | number | boolean> = {};
  for (const [k, v] of Object.entries(raw)) {
    if (v === undefined || !ALLOWED_TELEMETRY_ATTRS.has(k)) continue;
    if (typeof v === 'string') {
      if (SECRET_SNIPPET_RE.test(v)) continue;
      out[k] = k === 'error.code' ? safeTelemetryCode(v) : v.slice(0, 128);
    } else if (typeof v === 'number') {
      if (Number.isFinite(v)) out[k] = v;
    } else if (typeof v === 'boolean') {
      out[k] = v;
    }
  }
  return out;
}

export interface ExportableSpanRecord {
  traceId: string;
  spanId: string;
  parentSpanId?: string;
  name: string;
  startTimeUnixNano: string;
  endTimeUnixNano: string;
  attributes: Record<string, string | number | boolean>;
  status: 'ok' | 'error';
  errorCode?: string;
}

export interface OtlpExporterOptions {
  enabled: boolean;
  endpoint: string;
  serviceName?: string;
  maxQueueSize?: number;
  maxBatchSize?: number;
  timeoutMs?: number;
  fetchFn?: typeof fetch;
}

function toOtlpAttributes(attrs: Record<string, string | number | boolean>) {
  return Object.entries(attrs).map(([key, val]) => {
    if (typeof val === 'boolean') return { key, value: { boolValue: val } };
    if (typeof val === 'number') {
      return Number.isInteger(val)
        ? { key, value: { intValue: String(val) } }
        : { key, value: { doubleValue: val } };
    }
    return { key, value: { stringValue: val } };
  });
}

/**
 * Bounded, fail-open async OTLP/HTTP JSON trace exporter (default OFF).
 * Export errors, timeouts, or unreachable collectors NEVER throw into or block agent turns.
 */
export class BoundedOtlpHttpExporter {
  private readonly enabled: boolean;
  private readonly endpoint: string;
  private readonly serviceName: string;
  private readonly maxQueueSize: number;
  private readonly maxBatchSize: number;
  private readonly timeoutMs: number;
  private readonly fetchFn: typeof fetch;
  private readonly queue: ExportableSpanRecord[] = [];
  private droppedCount = 0;
  private exportedCount = 0;
  private failedBatches = 0;
  private flushing: Promise<void> | null = null;

  constructor(opts: OtlpExporterOptions) {
    this.enabled = Boolean(opts.enabled && opts.endpoint?.trim());
    this.endpoint = opts.endpoint.trim();
    this.serviceName = safeTelemetryName(opts.serviceName?.trim() ?? '', 'kubea-agent-sidecar');
    this.maxQueueSize = Math.max(8, Math.min(2048, opts.maxQueueSize ?? 256));
    this.maxBatchSize = Math.max(1, Math.min(128, opts.maxBatchSize ?? 32));
    this.timeoutMs = Math.max(200, Math.min(15_000, opts.timeoutMs ?? 3000));
    this.fetchFn = opts.fetchFn ?? globalThis.fetch;
  }

  enqueue(span: ExportableSpanRecord, opts?: { preScrubbed?: boolean }): void {
    if (!this.enabled) return;
    if (this.queue.length >= this.maxQueueSize) {
      this.queue.shift();
      this.droppedCount += 1;
    }
    const cleanSpan: ExportableSpanRecord = opts?.preScrubbed
      ? span
      : {
          ...span,
          name: safeTelemetryName(span.name, 'kubea.span'),
          attributes: scrubTelemetryAttributes(span.attributes),
          ...(span.errorCode ? { errorCode: safeTelemetryCode(span.errorCode) } : {}),
        };
    this.queue.push(cleanSpan);
    if (this.queue.length >= this.maxBatchSize && !this.flushing) {
      void this.flush();
    }
  }

  buildOtlpPayload(spans: readonly ExportableSpanRecord[]): Record<string, unknown> {
    return {
      resourceSpans: [
        {
          resource: {
            attributes: toOtlpAttributes({ 'service.name': this.serviceName }),
          },
          scopeSpans: [
            {
              scope: { name: 'kubea.sidecar.telemetry', version: '1.0.0' },
              spans: spans.map((s) => ({
                traceId: s.traceId,
                spanId: s.spanId,
                ...(s.parentSpanId ? { parentSpanId: s.parentSpanId } : {}),
                name: s.name,
                kind: 1,
                startTimeUnixNano: s.startTimeUnixNano,
                endTimeUnixNano: s.endTimeUnixNano,
                attributes: toOtlpAttributes(s.attributes),
                status: {
                  code: s.status === 'error' ? 2 : 1,
                  ...(s.errorCode ? { message: s.errorCode } : {}),
                },
              })),
            },
          ],
        },
      ],
    };
  }

  async flush(): Promise<void> {
    if (!this.enabled) return;
    if (this.flushing) {
      await this.flushing;
      return;
    }
    if (this.queue.length === 0) return;
    this.flushing = (async () => {
      while (this.queue.length > 0) {
        const batch = this.queue.splice(0, this.maxBatchSize);
        const payload = this.buildOtlpPayload(batch);
        try {
          const res = await this.fetchFn(this.endpoint, {
            method: 'POST',
            headers: { 'content-type': 'application/json' },
            body: JSON.stringify(payload),
            signal: AbortSignal.timeout(this.timeoutMs),
          });
          if (res.ok) {
            this.exportedCount += batch.length;
          } else {
            this.failedBatches += 1;
          }
        } catch {
          this.failedBatches += 1;
          // Drop remaining queue on transport outage so shutdown never stalls.
          this.droppedCount += this.queue.length;
          this.queue.length = 0;
          break;
        }
      }
    })();
    try {
      await this.flushing;
    } finally {
      this.flushing = null;
    }
  }

  getStats() {
    return {
      enabled: this.enabled,
      queued: this.queue.length,
      exportedCount: this.exportedCount,
      droppedCount: this.droppedCount,
      failedBatches: this.failedBatches,
    };
  }
}
