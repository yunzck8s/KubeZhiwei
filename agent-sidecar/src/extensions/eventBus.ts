import type { SseEmitter } from '../harness/types.ts';
import type { PluginEventBusView, PluginEventEnvelope, PluginEventName } from './api.ts';

type EventListener = (payload: Readonly<Record<string, unknown>>) => void;

const SECRET_KEY_RE = /(?:api[_-]?key|token|secret|password|authorization|cookie|private[_-]?key|credential)/i;
const SECRET_VALUE_RE = /\b(?:Bearer\s+[A-Za-z0-9._~+/=-]{8,}|sk-[A-Za-z0-9_-]{12,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})\b/g;

function scrubEventValue(val: unknown, depth = 0): unknown {
  if (depth > 4) return '[TRUNCATED]';
  if (val === null || val === undefined) return val;
  if (typeof val === 'string') {
    const clean = val.replace(SECRET_VALUE_RE, '[REDACTED]');
    return clean.length > 1024 ? `${clean.slice(0, 1024)}...` : clean;
  }
  if (typeof val === 'number' || typeof val === 'boolean') return val;
  if (Array.isArray(val)) {
    return val.slice(0, 32).map((item) => scrubEventValue(item, depth + 1));
  }
  if (typeof val === 'object') {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(val as Record<string, unknown>)) {
      out[k] = SECRET_KEY_RE.test(k) ? '[REDACTED]' : scrubEventValue(v, depth + 1);
    }
    return out;
  }
  return String(val);
}

export function scrubEventPayload(payload: Record<string, unknown>): Readonly<Record<string, unknown>> {
  return Object.freeze(scrubEventValue(payload, 0) as Record<string, unknown>);
}

export interface TurnEventBusOptions {
  sessionId: string;
  turnId: string;
  emitSse?: SseEmitter;
  onListenerError?: (pluginId: string, event: PluginEventName, err: unknown) => void;
}

export class TurnEventBus {
  private readonly sessionId: string;
  private readonly turnId: string;
  private readonly emitSse?: SseEmitter;
  private readonly onListenerError?: (pluginId: string, event: PluginEventName, err: unknown) => void;
  private readonly listeners = new Map<PluginEventName, Set<{ pluginId: string; fn: EventListener }>>();
  private eventSeq = 0;
  private disposed = false;

  constructor(opts: TurnEventBusOptions) {
    this.sessionId = opts.sessionId;
    this.turnId = opts.turnId;
    this.emitSse = opts.emitSse;
    this.onListenerError = opts.onListenerError;
  }

  subscribe(pluginId: string, event: PluginEventName, fn: EventListener): () => void {
    if (this.disposed) return () => {};
    let set = this.listeners.get(event);
    if (!set) {
      set = new Set();
      this.listeners.set(event, set);
    }
    const entry = { pluginId, fn };
    set.add(entry);
    return () => {
      set?.delete(entry);
      if (set && set.size === 0) {
        this.listeners.delete(event);
      }
    };
  }

  emit(event: PluginEventName, payload: Record<string, unknown>): void {
    if (this.disposed) return;
    const safe = scrubEventPayload(payload);
    const set = this.listeners.get(event);
    if (!set || set.size === 0) return;
    for (const entry of [...set]) {
      try {
        entry.fn(safe);
      } catch (err) {
        this.onListenerError?.(entry.pluginId, event, err);
      }
    }
  }

  emitPluginEvent(pluginId: string, kind: string, payload: Record<string, unknown>, taskId?: string): PluginEventEnvelope | null {
    if (this.disposed) return null;
    const envelope: PluginEventEnvelope = {
      version: 1,
      plugin_id: pluginId,
      session_id: this.sessionId,
      turn_id: this.turnId,
      event_seq: ++this.eventSeq,
      ...(taskId ? { task_id: taskId } : {}),
      kind,
      payload: scrubEventPayload(payload),
    };
    this.emit('plugin_event', envelope as unknown as Record<string, unknown>);
    this.emitSse?.({ event: 'plugin_event', data: envelope });
    return envelope;
  }

  createView(
    pluginId: string,
    opts: { canSubscribe: boolean; canEmit: boolean; isFrozen: () => boolean },
  ): PluginEventBusView {
    return {
      on: (event, listener) => {
        if (!opts.canSubscribe) {
          throw new Error(`Plugin "${pluginId}" lacks capability "events.subscribe"`);
        }
        if (opts.isFrozen()) {
          throw new Error(`Plugin "${pluginId}" cannot subscribe after setup freeze`);
        }
        return this.subscribe(pluginId, event, listener);
      },
      emit: (event, payload) => {
        if (!opts.canEmit) {
          throw new Error(`Plugin "${pluginId}" lacks capability "events.emit"`);
        }
        this.emit(event, payload);
      },
      emitPluginEvent: (kind, payload, taskId) => {
        if (!opts.canEmit) {
          throw new Error(`Plugin "${pluginId}" lacks capability "events.emit"`);
        }
        this.emitPluginEvent(pluginId, kind, payload, taskId);
      },
    };
  }

  listenerCount(event?: PluginEventName): number {
    if (event) return this.listeners.get(event)?.size ?? 0;
    let count = 0;
    for (const set of this.listeners.values()) count += set.size;
    return count;
  }

  dispose(): void {
    this.disposed = true;
    this.listeners.clear();
  }
}
