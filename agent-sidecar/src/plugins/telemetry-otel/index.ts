import {
  InMemoryTelemetryContext,
  NOOP_TELEMETRY_CONTEXT,
  telemetryNow,
  type TelemetryContext,
} from '@earendil-works/pi-telemetry';
import type { KubeaPlugin, KubeaPluginFactory, PluginSnapshot, TelemetryAPI, TelemetrySpanHandle } from '../../extensions/api.ts';
import { TELEMETRY_OTEL_MANIFEST } from './manifest.ts';
import {
  BoundedOtlpHttpExporter,
  formatTraceparent,
  generateSpanId,
  generateTraceId,
  parseTraceparent,
  safeTelemetryCode,
  safeTelemetryName,
  scrubTelemetryAttributes,
  type ExportableSpanRecord,
} from './otlpExporter.ts';

export interface TelemetryRuntimeOptions {
  traceparent?: string;
  exportEnabled?: boolean;
  otlpEndpoint?: string;
  serviceName?: string;
  maxQueueSize?: number;
  maxBatchSize?: number;
  sampleRate?: number;
  timeoutMs?: number;
  fetchFn?: typeof fetch;
  recordInMemory?: boolean;
}

export interface TurnTelemetryRuntime {
  readonly api: TelemetryAPI;
  readonly piTelemetryContext: TelemetryContext;
  readonly rootTraceId: string;
  readonly rootSpanId: string;
  readonly rootTraceparent: string;
  readonly exporter: BoundedOtlpHttpExporter;
  getRecordedSpans(): readonly ExportableSpanRecord[];
  flush(): Promise<void>;
}

/**
 * Resolve telemetry options consistently from Go's `plugin_snapshot['telemetry-otel']`
 * (`enabled`, `config.{endpoint, service_name, sample_rate, timeout_ms, batch_size}`)
 * as well as backward-compatible sidecar keys (`export_enabled`, `otlp_endpoint`, `max_queue_size`).
 */
export function resolveTelemetryRuntimeOptions(
  traceparent?: string,
  pluginSnapshot?: PluginSnapshot,
  fetchFn?: typeof fetch,
): TelemetryRuntimeOptions {
  const snap = pluginSnapshot?.['telemetry-otel'];
  const cfg = (snap?.config ?? {}) as Record<string, unknown>;
  const endpoint = (
    typeof cfg.endpoint === 'string' && cfg.endpoint.trim()
      ? cfg.endpoint
      : typeof cfg.otlp_endpoint === 'string'
        ? cfg.otlp_endpoint
        : ''
  ).trim();
  const explicitDisabled = snap?.enabled === false;
  const exportEnabled = !explicitDisabled && Boolean((snap?.enabled || cfg.export_enabled) && endpoint);
  const sampleRate =
    typeof cfg.sample_rate === 'number' && Number.isFinite(cfg.sample_rate)
      ? Math.max(0, Math.min(1, cfg.sample_rate))
      : 1;
  return {
    traceparent,
    exportEnabled,
    otlpEndpoint: endpoint,
    serviceName: typeof cfg.service_name === 'string' ? cfg.service_name : undefined,
    maxQueueSize: typeof cfg.max_queue_size === 'number' ? cfg.max_queue_size : undefined,
    maxBatchSize: typeof cfg.batch_size === 'number' ? cfg.batch_size : undefined,
    sampleRate,
    timeoutMs: typeof cfg.timeout_ms === 'number' ? cfg.timeout_ms : undefined,
    fetchFn,
  };
}

function shouldSampleTrace(traceId: string, sampleRate: number): boolean {
  if (sampleRate >= 1) return true;
  if (sampleRate <= 0) return false;
  const tail = Number.parseInt(traceId.slice(-8), 16);
  if (!Number.isFinite(tail)) return true;
  return tail / 0xffffffff <= sampleRate;
}

function msToUnixNanoString(ms: number): string {
  const wholeMs = Math.max(0, Math.floor(ms));
  const fracMicros = Math.max(0, Math.round((ms - wholeMs) * 1000));
  return (BigInt(wholeMs) * 1_000_000n + BigInt(fracMicros) * 1_000n).toString();
}

/**
 * Per-turn telemetry runtime backed by `@earendil-works/pi-telemetry` + W3C traceparent
 * propagation + strict attribute scrubbing + bounded optional OTLP/HTTP JSON export.
 */
export function createTurnTelemetryRuntime(opts: TelemetryRuntimeOptions = {}): TurnTelemetryRuntime {
  const parsed = parseTraceparent(opts.traceparent);
  const rootTraceId = parsed?.traceId ?? generateTraceId();
  const rootParentSpanId = parsed?.parentSpanId;
  const rootSpanId = generateSpanId();
  const traceFlags = parsed?.traceFlags ?? '01';
  const rootTraceparent = formatTraceparent(rootTraceId, rootSpanId, traceFlags);

  const sampleRate =
    typeof opts.sampleRate === 'number' && Number.isFinite(opts.sampleRate)
      ? Math.max(0, Math.min(1, opts.sampleRate))
      : 1;
  const sampled = shouldSampleTrace(rootTraceId, sampleRate);
  const exportEnabled = Boolean(opts.exportEnabled && opts.otlpEndpoint?.trim() && sampled);
  const recordInMemory = opts.recordInMemory ?? true;
  const piCtx = recordInMemory ? new InMemoryTelemetryContext() : NOOP_TELEMETRY_CONTEXT;
  const exporter = new BoundedOtlpHttpExporter({
    enabled: exportEnabled,
    endpoint: opts.otlpEndpoint ?? '',
    serviceName: opts.serviceName,
    maxQueueSize: opts.maxQueueSize,
    maxBatchSize: opts.maxBatchSize,
    timeoutMs: opts.timeoutMs,
    fetchFn: opts.fetchFn,
  });
  const recordedSpans: ExportableSpanRecord[] = [];
  const maxLocalSpans = 256;
  let turnStarted = false;

  const startSpan: TelemetryAPI['startSpan'] = async (rawName, attrs, fn) => {
    const name = safeTelemetryName(rawName, 'kubea.span');
    // The traceparent sent to the model and MCP must identify the actual turn span.
    const isRoot = name === 'kubea.turn' && !turnStarted;
    if (isRoot) turnStarted = true;
    const spanId = isRoot ? rootSpanId : generateSpanId();
    const spanTraceparent = formatTraceparent(rootTraceId, spanId, traceFlags);
    const startMs = telemetryNow();
    const collectedAttrs = scrubTelemetryAttributes({ 'span.name': name, ...attrs });
    let status: 'ok' | 'error' = 'ok';
    let errorCode: string | undefined;

    return await piCtx.startSpan(
      { name, attributes: collectedAttrs },
      async (piSpan) => {
        const handle: TelemetrySpanHandle = {
          traceId: rootTraceId,
          spanId,
          traceparent: spanTraceparent,
          setAttributes(extra) {
            const safe = scrubTelemetryAttributes(extra);
            Object.assign(collectedAttrs, safe);
            piSpan.setAttributes(safe);
          },
          addEvent(evName, evAttrs) {
            piSpan.addEvent(evName, scrubTelemetryAttributes(evAttrs ?? {}));
          },
          setError(code) {
            status = 'error';
            errorCode = safeTelemetryCode(code);
            collectedAttrs['error.code'] = errorCode;
            collectedAttrs.status = 'error';
            piSpan.setStatus({ status: 'error', error: { name: errorCode, message: errorCode } });
          },
        };

        try {
          const result = await fn(handle);
          if (!collectedAttrs.status) collectedAttrs.status = status;
          return result;
        } catch (err) {
          if (status !== 'error') {
            status = 'error';
            errorCode = 'internal';
            collectedAttrs['error.code'] = errorCode;
            collectedAttrs.status = 'error';
            piSpan.setStatus({ status: 'error', error: { name: errorCode, message: errorCode } });
          }
          throw err;
        } finally {
          const endMs = telemetryNow();
          collectedAttrs.duration_ms = Math.max(0, Math.round(endMs - startMs));
          const record: ExportableSpanRecord = {
            traceId: rootTraceId,
            spanId,
            parentSpanId: isRoot ? rootParentSpanId : rootSpanId,
            name,
            startTimeUnixNano: msToUnixNanoString(startMs),
            endTimeUnixNano: msToUnixNanoString(endMs),
            attributes: { ...collectedAttrs },
            status,
            ...(errorCode ? { errorCode } : {}),
          };
          if (recordedSpans.length >= maxLocalSpans) recordedSpans.shift();
          recordedSpans.push(record);
          exporter.enqueue(record, { preScrubbed: true });
        }
      },
    );
  };

  const api: TelemetryAPI = {
    traceparent: rootTraceparent,
    startSpan,
    recordMetric(name, value, attrs) {
      if (!Number.isFinite(value)) return;
      const safe = scrubTelemetryAttributes(attrs ?? {});
      piCtx.metrics?.histogram(name).record(value, safe);
    },
  };

  return {
    api,
    piTelemetryContext: piCtx,
    rootTraceId,
    rootSpanId,
    rootTraceparent,
    exporter,
    getRecordedSpans: () => [...recordedSpans],
    flush: () => exporter.flush(),
  };
}

/** Snapshot completed spans before the terminal SSE event. Do not wait for asynchronous OTLP delivery. */
export function turnTelemetrySummary(runtime: TurnTelemetryRuntime, incoming: string | undefined, apiDurationMs: number) {
  const spans = runtime.getRecordedSpans();
  const root = spans.find((span) => span.spanId === runtime.rootSpanId);
  const parent = parseTraceparent(incoming);
  const stats = runtime.exporter.getStats();
  return {
    span_count: spans.length,
    turn_duration_ms: root?.attributes.duration_ms,
    main_api_duration_ms: Math.round(apiDurationMs),
    traceparent_continued: Boolean(parent && root?.traceId === parent.traceId && root.parentSpanId === parent.parentSpanId),
    export_enabled: stats.enabled,
    exported_count: stats.exportedCount,
  };
}

export function createTelemetryOtelPluginFactory(
  onTelemetryReady?: (runtime: TurnTelemetryRuntime) => void,
  fetchFn?: typeof fetch,
): KubeaPluginFactory {
  return {
    manifest: TELEMETRY_OTEL_MANIFEST,
    create(): KubeaPlugin {
      let runtime: TurnTelemetryRuntime | null = null;
      return {
        manifest: TELEMETRY_OTEL_MANIFEST,
        setup(api) {
          const cfg = api.config as Record<string, unknown>;
          const resolved = resolveTelemetryRuntimeOptions(
            api.scope.traceparent,
            { 'telemetry-otel': { enabled: true, config: cfg } },
            fetchFn,
          );
          runtime = createTurnTelemetryRuntime(resolved);
          onTelemetryReady?.(runtime);

          api.events.on('tool_end', (ev) => {
            runtime?.api.recordMetric('kubea.tool.duration_ms', Number(ev.duration_ms ?? 0), {
              'tool.name': typeof ev.tool_name === 'string' ? ev.tool_name : undefined,
              status: ev.is_error ? 'error' : 'ok',
            });
          });
          api.events.on('compaction', (ev) => {
            runtime?.api.recordMetric('kubea.compaction.saved_tokens', Number(ev.saved_tokens ?? 0), {
              stage: 'compaction',
              compacted: true,
            });
          });
        },
        async dispose() {
          await runtime?.flush();
          runtime = null;
        },
      };
    },
  };
}

export {
  TELEMETRY_OTEL_MANIFEST,
  BoundedOtlpHttpExporter,
  parseTraceparent,
  formatTraceparent,
  generateTraceId,
  generateSpanId,
  scrubTelemetryAttributes,
};
