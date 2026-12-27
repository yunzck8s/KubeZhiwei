import assert from 'node:assert/strict';
import { test } from 'node:test';
import { tmpdir } from 'node:os';
import { createSidecarTurnManager } from '../src/sessionBridge.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';

function shellManager() {
  return createSidecarTurnManager({
    workspaceBase: tmpdir(),
    claudeConfigDir: tmpdir(),
    piHarness: { ...createPiHarness(), runTurn: async () => assert.fail('直通命令不得进入 Pi 模型') },
  });
}

const request = {
  message: '! echo test',
  sdk_session_id: 'pi:shell',
  execution_scope: { allow_platform_shell: true },
};

for (const mode of ['stop', 'disconnect'] as const) {
  test(`Shell 启动期间 ${mode} 不执行命令且只发送一个取消终态`, async () => {
    const manager = shellManager();
    const controller = new AbortController();
    const events: string[] = [];
    const pending = manager.runTurn({
      ...request, session_id: mode === 'stop' ? 'shell-stop' : undefined, turn_id: `t-shell-${mode}`,
    }, ({ event, data }) => {
      assert.notEqual(event, 'tool_call_start');
      events.push(event === 'error' ? (data as { code: string }).code : event);
    }, controller.signal);
    // 同一事件循环内取消，此时目录准备尚未完成。
    if (mode === 'stop') assert.equal(manager.abortSession('shell-stop', '停止', 't-shell-stop'), true);
    else controller.abort();
    await pending;
    assert.deepEqual(events, ['aborted']);
    assert.equal(manager.activeSessionCount(), 0);
  });
}

test('旧命令清理和迟到的断连不影响接管后的命令', async () => {
  const manager = shellManager();
  const previous = new AbortController();
  const req = { ...request, session_id: 'shell-replace', turn_id: 't-shell-1' };
  const first = manager.runTurn(req, ({ event, data }) => {
    assert.equal(event, 'error');
    assert.equal((data as { code: string }).code, 'aborted');
  }, previous.signal);
  const events: string[] = [];
  const second = manager.runTurn({ ...req, turn_id: 't-shell-2' }, ({ event, data }) => {
    events.push(event === 'error' ? (data as { code: string }).code : event);
    if (event === 'init') {
      previous.abort();
      assert.equal(manager.abortSession(req.session_id, '停止新命令', 't-shell-2'), true);
    }
    assert.notEqual(event, 'tool_call_start');
  }, new AbortController().signal);
  await Promise.all([first, second]);
  assert.deepEqual(events, ['init', 'aborted']);
  assert.equal(manager.activeSessionCount(), 0);
});
