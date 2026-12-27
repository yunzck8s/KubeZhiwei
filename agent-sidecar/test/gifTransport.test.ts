import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { config } from '../src/config.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import { createLocalSessionStore } from '../src/harness/pi/sessionStore.ts';
import { resolveUserWorkspacePath } from '../src/userConfigDir.ts';

// Complete single-frame GIF89a, 2 × 1 red pixels.
const gifBase64 = 'R0lGODlhAgABAIAAAExpcf8AACH5BAUAAAAALAAAAAACAAEAAAICTAoAOw==';
const path = 'uploads/sample.gif';

function anthropicReply(read: boolean): Response {
  const events = [
    { type: 'message_start', message: {
      id: 'msg_gif', type: 'message', role: 'assistant', content: [], model: 'vision',
      stop_reason: null, stop_sequence: null, usage: { input_tokens: 10, output_tokens: 0 },
    } },
    { type: 'content_block_start', index: 0, content_block: read
      ? { type: 'tool_use', id: 'call_read', name: 'Read', input: {} }
      : { type: 'text', text: '' } },
    { type: 'content_block_delta', index: 0, delta: read
      ? { type: 'input_json_delta', partial_json: JSON.stringify({ file_path: path }) }
      : { type: 'text_delta', text: 'OK' } },
    { type: 'content_block_stop', index: 0 },
    { type: 'message_delta', delta: { stop_reason: read ? 'tool_use' : 'end_turn', stop_sequence: null }, usage: { output_tokens: 5 } },
    { type: 'message_stop' },
  ];
  const body = events.map((e) => 'event: ' + e.type + '\ndata: ' + JSON.stringify(e) + '\n\n').join('');
  return new Response(body, { headers: { 'content-type': 'text/event-stream' } });
}

test('Anthropic request preserves small GIF MIME and bytes for both direct attachments and Read results', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pi-gif-'));
  const previous = { workspaceBase: config.workspaceBase };
  Object.assign(config, { workspaceBase: join(root, 'workspace') });
  t.after(() => {
    Object.assign(config, previous);
    rmSync(root, { recursive: true, force: true });
  });
  const ws = resolveUserWorkspacePath(config.workspaceBase, 'w1', 'alice', { allowLegacyRoot: false });
  mkdirSync(join(ws, 'uploads'), { recursive: true });
  const bytes = Buffer.from(gifBase64, 'base64');
  writeFileSync(join(ws, path), bytes);

  type Block = { type: string; source?: unknown; content?: Block[]; tool_use_id?: string };
  const requests: Block[][] = [];
  t.mock.method(globalThis, 'fetch', async (input: unknown, init: RequestInit) => {
    if (!String(input).includes('/v1/messages')) return Response.json({ data: {} });
    const { messages } = JSON.parse(String(init.body));
    requests.push(messages.at(-1).content);
    return anthropicReply(requests.length === 1);
  });
  const harness = createPiHarness({
    sessionStore: createLocalSessionStore(join(root, 'sessions')),
    resolveK8sMcp: async () => null,
    postAudit: () => {},
    mcpBridge: {
      prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
      clearCache: () => {}, cachedEntryCount: () => 0, pooledClientCount: () => 0, closePool: async () => {},
    },
  });
  const events: string[] = [];
  await harness.runTurn({
    session_id: 's-gif', turn_id: 't-gif', user_id: 'alice', workspace_id: 'w1', message: 'inspect',
    attachments: [{ path, size: bytes.length, mime: 'image/gif' }],
    execution_scope: { user_id: 'alice', allow_platform_shell: false },
    credentials: { model: 'vision', api_protocol: 'anthropic-messages', base_url: 'http://mock.invalid', api_key: 'test' },
  }, (e) => events.push(e.event), new AbortController().signal);

  assert.ok(events.includes('done'), events.join(','));
  assert.equal(requests.length, 2);
  const result = requests[1].find((b) => b.type === 'tool_result' && b.tool_use_id === 'call_read');
  assert.ok(Array.isArray(result?.content));
  for (const content of [requests[0], result.content]) {
    const images = content.filter((b) => b.type === 'image');
    assert.equal(images.length, 1);
    const [block] = images;
    assert.deepEqual(block.source, { type: 'base64', media_type: 'image/gif', data: gifBase64 });
  }
});
