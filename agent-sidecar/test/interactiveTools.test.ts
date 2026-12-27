import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, symlinkSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import {
  INTERACTIVE_USER_TOOLS,
  SAFE_AUTO_TOOLS,
  buildConfirmedToolInput,
  isAllowedWritePath,
  isInteractiveUserTool,
  normalizeWorkspaceRelPath,
  sanitizeUserAnswers,
} from '../src/interactiveTools.ts';

test('isInteractiveUserTool covers AskUserQuestion, ExitPlanMode, and k8s_prepare_secret_update only', () => {
  assert.equal(isInteractiveUserTool('AskUserQuestion'), true);
  assert.equal(isInteractiveUserTool('ExitPlanMode'), true);
  assert.equal(isInteractiveUserTool('mcp__kubea__k8s_prepare_secret_update'), true);
  assert.equal(INTERACTIVE_USER_TOOLS.size, 3);
  assert.equal(isInteractiveUserTool('EnterPlanMode'), false);
  assert.equal(isInteractiveUserTool('Bash'), false);
  assert.equal(isInteractiveUserTool('mcp__kubea__k8s_apply_yaml'), false);
});

test('SAFE_AUTO_TOOLS includes EnterPlanMode and readonly MCP resource tools', () => {
  for (const name of [
    'Read',
    'Glob',
    'Grep',
    'EnterPlanMode',
    'ListMcpResourcesTool',
    'ReadMcpResourceTool',
    'ReadMcpResourceDirTool',
  ]) {
    assert.equal(SAFE_AUTO_TOOLS.has(name), true, `${name} should be in SAFE_AUTO_TOOLS`);
  }
  assert.equal(SAFE_AUTO_TOOLS.has('AskUserQuestion'), false);
  assert.equal(SAFE_AUTO_TOOLS.has('ExitPlanMode'), false);
});

test('isAllowedWritePath permits workspace, CLAUDE.md, plans/, and memory/, and denies out-of-bounds paths', () => {
  const root = resolve(process.cwd(), 'tmp-ws-test-root');
  const ws = join(root, 'workspaces', 'sess-1');
  const claudeDir = join(root, 'claude');

  assert.equal(isAllowedWritePath('./report.md', ws, claudeDir), true);
  assert.equal(isAllowedWritePath(join(ws, 'sub', 'index.html'), ws, claudeDir), true);
  assert.equal(isAllowedWritePath(join(claudeDir, 'CLAUDE.md'), ws, claudeDir), true);
  assert.equal(isAllowedWritePath(join(claudeDir, 'plans', 'my-plan.md'), ws, claudeDir), true);
  assert.equal(isAllowedWritePath(join(claudeDir, 'memory', 'MEMORY.md'), ws, claudeDir), true);

  assert.equal(isAllowedWritePath('../other-ws/secret.txt', ws, claudeDir), false);
  assert.equal(isAllowedWritePath(join(root, 'tmp', 'hack.sh'), ws, claudeDir), false);
  assert.equal(isAllowedWritePath(join(claudeDir, 'settings.json'), ws, claudeDir), false);
  assert.equal(isAllowedWritePath(join(claudeDir, 'skills', 'foo', 'SKILL.md'), ws, claudeDir), false);
  assert.equal(isAllowedWritePath('', ws, claudeDir), false);
});

test('isAllowedWritePath blocks symlink/junction escapes pointing outside workspace', () => {
  const base = mkdtempSync(join(tmpdir(), 'kubea-symlink-guard-'));
  try {
    const ws = join(base, 'workspace');
    const outside = join(base, 'outside');
    const claudeDir = join(base, 'claude');
    mkdirSync(ws, { recursive: true });
    mkdirSync(outside, { recursive: true });
    mkdirSync(claudeDir, { recursive: true });

    const escapeLink = join(ws, 'escape-dir');
    symlinkSync(outside, escapeLink, process.platform === 'win32' ? 'junction' : 'dir');

    assert.equal(isAllowedWritePath(join(ws, 'normal.md'), ws, claudeDir), true);
    assert.equal(isAllowedWritePath(join(escapeLink, 'secret.txt'), ws, claudeDir), false);
    assert.equal(isAllowedWritePath(join(escapeLink, 'nested', 'secret.txt'), ws, claudeDir), false);
  } finally {
    rmSync(base, { recursive: true, force: true });
  }
});

test('normalizeWorkspaceRelPath returns empty string for paths outside workspaceCwd', () => {
  const root = resolve(process.cwd(), 'tmp-ws-test-root');
  const ws = join(root, 'workspaces', 'sess-1');
  const claudeDir = join(root, 'claude');

  assert.equal(normalizeWorkspaceRelPath('./docs/report.md', ws), 'docs/report.md');
  assert.equal(normalizeWorkspaceRelPath(join(ws, 'index.html'), ws), 'index.html');
  assert.equal(normalizeWorkspaceRelPath(ws, ws), '');
  assert.equal(normalizeWorkspaceRelPath(join(claudeDir, 'plans', 'plan-a.md'), ws), '');
  assert.equal(normalizeWorkspaceRelPath(join(claudeDir, 'CLAUDE.md'), ws), '');
});

test('sanitizeUserAnswers and buildConfirmedToolInput preserve single/multi answers and empty skip object', () => {
  assert.equal(sanitizeUserAnswers(undefined), undefined);
  assert.equal(sanitizeUserAnswers(null), undefined);
  assert.equal(sanitizeUserAnswers(['a']), undefined);

  assert.deepEqual(sanitizeUserAnswers({}), {});
  assert.deepEqual(
    sanitizeUserAnswers({
      '要排查哪个命名空间？': 'prod-api',
      '需要执行哪些动作？': '收集日志, 导出线程栈',
      ignoredNumber: 123,
    }),
    {
      '要排查哪个命名空间？': 'prod-api',
      '需要执行哪些动作？': '收集日志, 导出线程栈',
    },
  );

  const original = {
    questions: [{ question: '要排查哪个命名空间？', header: '命名空间', multiSelect: false }],
  };
  assert.deepEqual(
    buildConfirmedToolInput('AskUserQuestion', original, { '要排查哪个命名空间？': 'prod-api' }),
    { ...original, answers: { '要排查哪个命名空间？': 'prod-api' } },
  );
  assert.deepEqual(buildConfirmedToolInput('AskUserQuestion', original, {}), { ...original, answers: {} });
  assert.deepEqual(buildConfirmedToolInput('AskUserQuestion', original, undefined), original);
  assert.deepEqual(buildConfirmedToolInput('Bash', { command: 'kubectl delete pod x' }, { q: 'a' }), {
    command: 'kubectl delete pod x',
  });

  const secretOriginal = { namespace: 'prod', name: 'db-cred', keys: ['DB_PASSWORD'] };
  assert.deepEqual(
    buildConfirmedToolInput('mcp__kubea__k8s_prepare_secret_update', secretOriginal, {
      ticket_id: '  tkt-abc-123  ',
      secret_plaintext: 'MUST_NOT_BE_COPIED',
    }),
    { ...secretOriginal, ticket_id: 'tkt-abc-123' },
  );
  assert.throws(
    () => buildConfirmedToolInput('mcp__kubea__k8s_prepare_secret_update', secretOriginal, { ticket_id: '   ' }),
    /ticket_id/,
  );
  assert.throws(
    () => buildConfirmedToolInput('mcp__kubea__k8s_prepare_secret_update', secretOriginal, undefined),
    /ticket_id/,
  );
});
