import type { AgentMessage } from '@earendil-works/pi-agent-core';
import type { HistoryMessage } from '../types.ts';
import { isMemoryTool } from '../../remediationPermissions.ts';
import type { PiSessionEntry } from './sessionStore.ts';

type Body = Record<string, unknown>;
const object = (v: unknown): v is Body => !!v && typeof v === 'object' && !Array.isArray(v);
const isCall = (v: unknown): v is Body => object(v) && v.type === 'toolCall' && isMemoryTool(v.name);

// Memory records are resolved afresh by Go. A transcript is never an alternative memory store.
// Preserve entry IDs and call/result pairing on disk so fork, retry and step cursors stay stable.
export function memoryReceipt<T>(value: T): T {
  if (!object(value)) return value;
  if (value.role === 'toolResult' && isMemoryTool(value.toolName)) {
    return { role: 'toolResult', toolCallId: value.toolCallId, toolName: value.toolName,
      content: [{ type: 'text', text: '[记忆操作]' }], isError: !!value.isError, timestamp: value.timestamp } as T;
  }
  if (value.role !== 'assistant' || !Array.isArray(value.content) || !value.content.some(isCall)) return value;
  return { ...value, content: value.content.map(b =>
    isCall(b) ? { type: 'toolCall', name: b.name, id: b.id, arguments: {} } : b) };
}

// Remove both halves for model input, including old results that only carry an ID.
// Keep normal assistant text and non-memory siblings from parallel tool batches.
function project<T>(values: readonly T[], body: (v: T) => unknown, replace: (v: T, payload: Body) => T): T[] {
  const hidden = new Set<Body>();
  const calls = new Map<unknown, Body>();
  for (const v of values) {
    const m = body(v);
    if (!object(m)) continue;
    if (m.role === 'assistant' && Array.isArray(m.content)) {
      for (const b of m.content) {
        if (!object(b) || b.type !== 'toolCall') continue;
        if (b.id) calls.set(b.id, b);
        if (isMemoryTool(b.name)) hidden.add(b);
      }
    } else if (m.role === 'toolResult') {
      const call = calls.get(m.toolCallId);
      if (isMemoryTool(m.toolName) || (call && hidden.has(call))) {
        if (call) hidden.add(call);
        hidden.add(m);
      }
      calls.delete(m.toolCallId);
    }
  }
  const out: T[] = [];
  for (const v of values) {
    const m = body(v);
    if (object(m)) {
      if (hidden.has(m)) continue;
      if (m.role === 'assistant' && Array.isArray(m.content)) {
        const content = m.content.filter(b => !object(b) || !hidden.has(b));
        if (content.length !== m.content.length) {
          if (content.length) out.push(replace(v, { ...m, content }));
          continue;
        }
      }
    }
    out.push(v);
  }
  return out;
}

export function withoutMemoryTools(messages: readonly AgentMessage[]): AgentMessage[] {
  return project(messages, m => m, (_, m) => m as AgentMessage);
}

export function projectMemoryHistory(entries: readonly PiSessionEntry[]): PiSessionEntry[] {
  return project(entries, e => e.entry_type === 'message' ? e.payload : null, (e, payload) => ({ ...e, payload }));
}

export function projectLegacyMemory(messages: readonly HistoryMessage[]): HistoryMessage[] {
  const visible = new Set<string>();
  return messages.map(m => {
    const tools = m.tools.filter(t => {
      if (isMemoryTool(t.name)) {
        if (t.id) visible.delete(t.id);
        return false;
      }
      if (t.id) visible.add(t.id);
      return true;
    });
    const results = m.results.filter(r => r.tool_use_id && visible.delete(r.tool_use_id));
    return { ...m, tools, results };
  });
}
