// Pi prepares calls one at a time, then executes the approved batch in parallel.
// afterToolCall receives the same toolCall as beforeToolCall. When our after
// hook returns undefined, Pi forwards that exact result to tool_execution_end.
// Use those identities rather than correlating parallel completions by raw ID.
export function createInvocationTracker(allocate: (id: string) => number) {
  const pending = new Map<string, number[]>();
  const prepared = new WeakMap<object, number>();
  const completed = new WeakMap<object, { id: string; seq: number }[]>();

  function start(id: string) {
    const seq = allocate(id);
    const list = pending.get(id);
    if (list) list.push(seq);
    else pending.set(id, [seq]);
    return seq;
  }

  return {
    start,
    prepare(call: { id: string }) {
      const seq = pending.get(call.id)?.at(-1) ?? start(call.id);
      prepared.set(call, seq);
      return seq;
    },
    executed(call: { id: string }, result: object) {
      const seq = prepared.get(call);
      if (seq === undefined) throw new Error('missing Pi tool preparation');
      const list = completed.get(result) ?? [];
      list.push({ id: call.id, seq });
      completed.set(result, list);
    },
    end(id: string, result: object) {
      const list = pending.get(id);
      if (!list?.length) return;
      const done = completed.get(result);
      const idx = done?.findIndex(item => item.id === id) ?? -1;
      // Redelivery of a settled result must never consume a different call
      // with the same raw ID. An empty queue also marks an immediate result.
      if (done && idx < 0) return;
      if (!done) completed.set(result, []);
      const matched = idx >= 0 ? done?.splice(idx, 1)[0] : undefined;
      // A validation failure or deny immediately terminates the latest start
      // during serial preparation and has no afterToolCall.
      const pos = matched ? list.indexOf(matched.seq) : list.length - 1;
      if (pos < 0) return;
      const [seq] = list.splice(pos, 1);
      if (!list.length) pending.delete(id);
      return { seq, executed: Boolean(matched) };
    },
  };
}
