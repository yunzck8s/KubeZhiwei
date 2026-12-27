import test from 'node:test';
import assert from 'node:assert/strict';
import { RUNTIME_TASK_TOOLS, type TodoSnapshotItem } from '../src/taskState.ts';
import { createInteractiveAdapterTools } from '../src/harness/pi/interactiveAdapter.ts';

test('Pi registers only TodoWrite and emits full snapshots including empty lists', async () => {
  const snapshots: TodoSnapshotItem[][] = [];
  const tools = createInteractiveAdapterTools({
    claudeConfigDir: '/work',
    emitTodoUpdate: todos => snapshots.push(todos),
  });
  assert.deepEqual([...RUNTIME_TASK_TOOLS], ['TodoWrite']);
  assert.deepEqual(tools.filter(t => /^(Task|Todo)/.test(t.name)).map(t => t.name), ['TodoWrite']);
  const todo = tools.find(t => t.name === 'TodoWrite');
  assert.ok(todo);
  const start = { content: 'inspect', status: 'in_progress', activeForm: 'inspecting' };
  const finished = { content: 'inspect', status: 'completed' };
  await todo.execute('begin', { todos: [start] });
  await todo.execute('finish', { todos: [finished] });
  await todo.execute('clear', { todos: [] });
  assert.deepEqual(snapshots, [[start], [finished], []]);
});
