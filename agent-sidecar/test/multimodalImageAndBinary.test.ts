import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createAssistantMessageEventStream, type AssistantMessage, type Context } from '@earendil-works/pi-ai';
import { config } from '../src/config.ts';
import { createBuiltinTools } from '../src/harness/pi/builtinTools.ts';
import { IMAGE_BLOCK_TOKEN_ESTIMATE } from '../src/harness/pi/contentEstimate.ts';
import { compactMessagesIfNeeded, estimateMessageTokens } from '../src/harness/pi/compaction.ts';
import { createPiStreamMapper } from '../src/harness/pi/streamMapper.ts';
import { KUBEA_REQUEST_ID_HEADER, attachHttpStatus, buildPiModel, createProtocolStreamFn } from '../src/harness/pi/models.ts';
import { createPiHarness } from '../src/harness/pi/piHarness.ts';
import {
  MAX_IMAGE_RAW_BYTES,
  TARGET_IMAGE_RAW_BYTES,
  detectBinaryFile,
  detectImageMimeFromMagic,
  parseImageDimensions,
  readFilePrefix,
} from '../src/harness/pi/readFileMedia.ts';
import { createLocalSessionStore, stripNulCharsDeep, type PiSessionEntry } from '../src/harness/pi/sessionStore.ts';
import { entriesToHistoryMessages } from '../src/harness/pi/sessionTree.ts';
import { STEP_COMMIT_PERSIST_SOFT_LIMIT_BYTES, StepCommitter } from '../src/harness/pi/stepCommitter.ts';
import { isVisionRejectionError, wrapStreamWithVisionFallback } from '../src/harness/pi/visionFallback.ts';
import { pruneContextMessagesL1 } from '../src/plugins/context-manager/pruner.ts';
import { resolveUserWorkspacePath } from '../src/userConfigDir.ts';
import type { SseEvent } from '../src/harness/types.ts';

// Minimal valid 1x1 PNG
const TINY_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);

const TINY_GIF = Buffer.from(
  'R0lGODlhBAAFAIAAAExpcQAAACH5BAUAAAAALAAAAAAEAAUAAAIEhI+ZBQA7',
  'base64',
);

const TINY_WEBP = Buffer.from(
  'UklGRmgAAABXRUJQVlA4WAoAAAAQAAAACQAAEwAAQUxQSAoAAAABB9C7iAhERP8DVlA4IDgAAADQAgCdASoKABQAPm0qkUWkIqGYBABABsSgB2AAEiiAAP6k1//+hJ/8En/wSfun//ySPVzGWAAAAA==',
  'base64',
);

const TINY_JPEG = Buffer.from(
  '/9j/2wBDAAYEBQYFBAYGBQYHBwYIChAKCgkJChQODwwQFxQYGBcUFhYaHSUfGhsjHBYWICwgIyYnKSopGR8tMC0oMCUoKSj/2wBDAQcHBwoIChMKChMoGhYaKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCj/wAARCAADAAIDASIAAhEBAxEB/8QAFQABAQAAAAAAAAAAAAAAAAAAAAf/xAAUEAEAAAAAAAAAAAAAAAAAAAAA/8QAFQEBAQAAAAAAAAAAAAAAAAAABAb/xAAUEQEAAAAAAAAAAAAAAAAAAAAA/9oADAMBAAIRAxEAPwCUAKI9/9k=',
  'base64',
);

function makeAnthropicTextSSE(text: string): Response {
  const sse = [
    'event: message_start',
    'data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"test-model","stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":0}}}',
    '',
    'event: content_block_start',
    'data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}',
    '',
    'event: content_block_delta',
    `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":${JSON.stringify(text)}}}`,
    '',
    'event: content_block_stop',
    'data: {"type":"content_block_stop","index":0}',
    '',
    'event: message_delta',
    'data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}',
    '',
    'event: message_stop',
    'data: {"type":"message_stop"}',
    '',
  ].join('\n');
  return new Response(sse, { status: 200, headers: { 'content-type': 'text/event-stream' } });
}

function makeAssistantMsg(opts: {
  text?: string;
  toolCalls?: Array<{ id: string; name: string; arguments: Record<string, unknown> }>;
  stopReason?: 'stop' | 'toolUse' | 'error';
  errorMessage?: string;
}): AssistantMessage {
  const content: AssistantMessage['content'] = [];
  if (opts.text) content.push({ type: 'text', text: opts.text });
  for (const tc of opts.toolCalls ?? []) {
    content.push({ type: 'toolCall', id: tc.id, name: tc.name, arguments: tc.arguments });
  }
  return {
    role: 'assistant',
    content,
    api: 'anthropic-messages',
    provider: 'anthropic',
    model: '__kubea_main__',
    usage: {
      input: 100, output: 20, cacheRead: 0, cacheWrite: 0, totalTokens: 120,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: opts.stopReason ?? (opts.toolCalls?.length ? 'toolUse' : 'stop'),
    ...(opts.errorMessage ? { errorMessage: opts.errorMessage } : {}),
    timestamp: Date.now(),
  };
}

function makeFakeStream(msg: AssistantMessage, httpStatus?: number) {
  if (httpStatus !== undefined) attachHttpStatus(msg, httpStatus);
  const s = createAssistantMessageEventStream();
  queueMicrotask(() => {
    s.push({ type: 'start', partial: msg });
    if (msg.stopReason === 'error') {
      s.push({ type: 'error', reason: 'error', error: msg });
    } else {
      const tb = msg.content.find((b) => b.type === 'text') as { text?: string } | undefined;
      if (tb?.text) s.push({ type: 'text_delta', contentIndex: 0, delta: tb.text, partial: msg });
      s.push({ type: 'done', reason: msg.stopReason === 'toolUse' ? 'toolUse' : 'stop', message: msg });
    }
    s.end();
  });
  return s;
}

test('Read handles PNG/JPEG/GIF/WebP by magic bytes, intercepts downgraded/oversized/binary, and preserves text/SVG', async (t) => {
  const ws = mkdtempSync(join(tmpdir(), 'pi-media-read-'));
  const cfgDir = mkdtempSync(join(tmpdir(), 'pi-media-cfg-'));
  t.after(() => {
    rmSync(ws, { recursive: true, force: true });
    rmSync(cfgDir, { recursive: true, force: true });
  });

  writeFileSync(join(ws, 'a.png'), TINY_PNG);
  // JPEG saved with .png extension must use magic-byte MIME image/jpeg
  writeFileSync(join(ws, 'mismatch.png'), TINY_JPEG);
  writeFileSync(join(ws, 'c.gif'), TINY_GIF);
  writeFileSync(join(ws, 'd.webp'), TINY_WEBP);
  writeFileSync(join(ws, 'doc.pdf'), Buffer.from('%PDF-1.7\n%\xE2\xE3\xCF\xD3\n'));
  writeFileSync(join(ws, 'sheet.xlsx'), Buffer.from([0x50, 0x4b, 0x03, 0x04, 0x14, 0x00, 0x00, 0x00]));
  writeFileSync(join(ws, 'raw.bin'), Buffer.from('abc\x00def'));
  writeFileSync(join(ws, 'ctrl.bin'), Buffer.alloc(100, 0x02));
  writeFileSync(join(ws, 'notes.md'), '第一行\n第二行\n第三行\n');
  writeFileSync(join(ws, 'icon.svg'), '<svg xmlns="http://www.w3.org/2000/svg"></svg>');

  // Oversized PNG > MAX_IMAGE_RAW_BYTES with trailing padding
  const bigPng = Buffer.alloc(MAX_IMAGE_RAW_BYTES + 2048, 0xaa);
  TINY_PNG.copy(bigPng);
  writeFileSync(join(ws, 'huge.png'), bigPng);

  assert.equal(detectImageMimeFromMagic(TINY_PNG), 'image/png');
  assert.deepEqual(parseImageDimensions(TINY_PNG, 'image/png'), { width: 1, height: 1 });
  assert.deepEqual(parseImageDimensions(TINY_JPEG, 'image/jpeg'), { width: 2, height: 3 });
  assert.deepEqual(parseImageDimensions(TINY_GIF, 'image/gif'), { width: 4, height: 5 });
  assert.deepEqual(parseImageDimensions(TINY_WEBP, 'image/webp'), { width: 10, height: 20 });
  assert.equal(detectBinaryFile(Buffer.from('中文日志 正常文本\n'), 'app.log').isBinary, false);

  let visionOn = true;
  const tools = createBuiltinTools({
    workspaceCwd: ws,
    claudeConfigDir: cfgDir,
    allowPlatformShell: false,
    allowMemoryWrite: false,
    restricted: true,
    builtinToolsAccess: 'full',
    isVisionAvailable: () => visionOn,
    compressImageFn: async (buf, _mime, opts) => {
      if (buf.length > MAX_IMAGE_RAW_BYTES && opts.targetBytes <= TARGET_IMAGE_RAW_BYTES) {
        return { buf: TINY_JPEG, mime: 'image/jpeg' };
      }
      return null;
    },
  });
  const readTool = tools.find((x) => x.name === 'Read')!;
  const grepTool = tools.find((x) => x.name === 'Grep')!;

  // 1. Magic byte PNG/JPEG/GIF/WebP -> [text, image]
  for (const [name, wantMime] of [
    ['a.png', 'image/png'],
    ['mismatch.png', 'image/jpeg'],
    ['c.gif', 'image/gif'],
    ['d.webp', 'image/webp'],
  ] as const) {
    const res = await readTool.execute('c', { file_path: name });
    assert.equal(res.content.length, 2, name);
    assert.equal(res.content[0].type, 'text');
    assert.equal(res.content[1].type, 'image');
    if (res.content[1].type === 'image') {
      assert.equal(res.content[1].mimeType, wantMime, name);
      assert.ok(res.content[1].data.length > 0, name);
    }
  }

  // 2. Oversized image compressed below cap succeeds
  const compressedRes = await readTool.execute('big1', { file_path: 'huge.png' });
  assert.equal(compressedRes.content.length, 2);
  assert.equal(compressedRes.content[1].type, 'image');
  if (compressedRes.content[1].type === 'image') {
    assert.equal(compressedRes.content[1].mimeType, 'image/jpeg');
  }

  // 3. Oversized image when compressor returns null -> clean intercept text
  const noCompTools = createBuiltinTools({
    workspaceCwd: ws,
    claudeConfigDir: cfgDir,
    allowPlatformShell: false,
    allowMemoryWrite: false,
    restricted: true,
    builtinToolsAccess: 'full',
    compressImageFn: async () => null,
  });
  const bigIntercept = await noCompTools.find((x) => x.name === 'Read')!.execute('big2', { file_path: 'huge.png' });
  assert.equal(bigIntercept.content.length, 1);
  assert.equal(bigIntercept.content[0].type, 'text');
  assert.match(bigIntercept.content[0].text, /\[图片拦截\].*体积过大/);

  // 4. When vision downgraded -> clean Chinese [图片拦截] with zero image block and zero NUL
  visionOn = false;
  const downRes = await readTool.execute('down', { file_path: 'a.png' });
  assert.equal(downRes.content.length, 1);
  assert.equal(downRes.content[0].type, 'text');
  assert.match(downRes.content[0].text, /\[图片拦截\].*本轮仅处理文字.*重新上传/);
  assert.doesNotMatch(downRes.content[0].text, /不支持视觉|切换模型/);
  assert.equal(downRes.content[0].text.includes('\0'), false);

  // 5. Binary files intercepted cleanly
  for (const bin of ['doc.pdf', 'sheet.xlsx', 'raw.bin', 'ctrl.bin']) {
    const res = await readTool.execute(bin, { file_path: bin });
    assert.equal(res.content.length, 1, bin);
    assert.equal(res.content[0].type, 'text', bin);
    assert.match(res.content[0].text, /\[二进制文件拦截\]/, bin);
    assert.equal(res.content[0].text.includes('\0'), false, bin);
  }

  // 6. Text and SVG still work with offset/limit
  const txtRes = await readTool.execute('txt', { file_path: 'notes.md', offset: 2, limit: 1 });
  assert.equal(txtRes.content[0].type === 'text' ? txtRes.content[0].text : '', '2\t第二行');
  const svgRes = await readTool.execute('svg', { file_path: 'icon.svg' });
  assert.match(svgRes.content[0].type === 'text' ? svgRes.content[0].text : '', /<svg/);

  // 7. Grep skips PNG/binary files without returning NUL bytes
  const grepRes = await grepTool.execute('g', { pattern: 'IHDR|第二行' });
  const grepText = grepRes.content[0].type === 'text' ? grepRes.content[0].text : '';
  assert.match(grepText, /notes\.md:2:第二行/);
  assert.equal(grepText.includes('a.png'), false);
  assert.equal(grepText.includes('\0'), false);
});

test('file prefix reader resumes short reads from the probe and stops at the limit or early EOF', async () => {
  const source = Buffer.from('0123456789');
  const positions: number[] = [];
  const handle = {
    async read(buf: Buffer, offset: number, length: number, position: number) {
      positions.push(position);
      return { bytesRead: source.copy(buf, offset, position, position + Math.min(2, length)) };
    },
  } as Parameters<typeof readFilePrefix>[0];
  const head = await readFilePrefix(handle, 3);
  assert.equal(head.toString(), '012');
  assert.equal((await readFilePrefix(handle, 6, head)).toString(), '012345');
  assert.equal((await readFilePrefix(handle, 15, head)).toString(), '0123456789');
  assert.deepEqual(positions, [0, 2, 3, 5, 3, 5, 7, 9, 10]);
});

test('Read intercepts NUL after the 8 KiB probe in both full and capped text reads', async (t) => {
  const ws = mkdtempSync(join(tmpdir(), 'pi-late-nul-'));
  t.after(() => rmSync(ws, { recursive: true, force: true }));
  const tools = createBuiltinTools({
    workspaceCwd: ws, claudeConfigDir: ws, allowPlatformShell: false,
    allowMemoryWrite: false, restricted: true, builtinToolsAccess: 'full',
  });
  const read = tools.find((tool) => tool.name === 'Read')!;
  for (const size of [8193, 20 * 1024 * 1024 + 1]) {
    const bytes = Buffer.alloc(size, 65);
    bytes[8192] = 0;
    writeFileSync(join(ws, 'late.log'), bytes);
    const result = await read.execute('read', { file_path: 'late.log' });
    const block = result.content[0];
    assert.equal(block.type, 'text');
    assert.ok(block.text.startsWith('[二进制文件拦截]'), String(size));
    assert.ok(!block.text.includes('\0'));
  }
  const text = Buffer.alloc(20 * 1024 * 1024 + 1, 65);
  text.write('\n尾部', 512 * 1024 - 6);
  writeFileSync(join(ws, 'large.log'), text);
  const capped = (await read.execute('read', { file_path: 'large.log', offset: 2 })).content[0];
  assert.equal(capped.type, 'text');
  assert.match(capped.text, /^2\t尾\n.*512 KiB/);
});

test('Read caps numbered output at 256 KiB without splitting UTF-8 characters', async (t) => {
  const ws = mkdtempSync(join(tmpdir(), 'pi-read-utf8-'));
  t.after(() => rmSync(ws, { recursive: true, force: true }));
  const read = createBuiltinTools({
    workspaceCwd: ws, claudeConfigDir: ws, allowPlatformShell: false,
    allowMemoryWrite: false, restricted: true, builtinToolsAccess: 'full',
  }).find((tool) => tool.name === 'Read')!;
  const available = 256 * 1024 - Buffer.byteLength('1\t');
  for (const [prefix, end] of [['a'.repeat(available - 1), '😀'], ['中'.repeat(Math.floor(available / 3)), '文'], ['a'.repeat(available - 4), '😀']]) {
    writeFileSync(join(ws, 'text.log'), prefix + end);
    const block = (await read.execute('read', { file_path: 'text.log' })).content[0];
    assert.equal(block.type, 'text');
    const fits = Buffer.byteLength(prefix + end) === available;
    assert.ok(block.text === '1\t' + prefix + (fits ? end : '\n... (truncated at 256 KiB)'));
  }
});

test('Grep reports oversized skipped files with and without matches in scanned logs', async (t) => {
  const ws = mkdtempSync(join(tmpdir(), 'pi-grep-limit-'));
  t.after(() => rmSync(ws, { recursive: true, force: true }));
  const tools = createBuiltinTools({
    workspaceCwd: ws, claudeConfigDir: ws, allowPlatformShell: false,
    allowMemoryWrite: false, restricted: true, builtinToolsAccess: 'full',
  });
  const grep = tools.find((tool) => tool.name === 'Grep')!;
  const bytes = Buffer.alloc(20 * 1024 * 1024 + 1, 65);
  bytes.write('NEEDLE\n');
  writeFileSync(join(ws, 'large.log'), bytes);
  writeFileSync(join(ws, 'small.log'), 'small result');
  for (const pattern of ['NEEDLE', 'small']) {
    const block = (await grep.execute('grep', { pattern })).content[0];
    assert.equal(block.type, 'text');
    assert.match(block.text, /跳过 1 个超过 20 MiB/);
    if (pattern === 'small') assert.match(block.text, /small.log:1:small result/);
    else assert.doesNotMatch(block.text, /\(no matches\)/);
  }
  writeFileSync(join(ws, 'large.log'), bytes.subarray(0, -1));
  assert.equal((await grep.execute('grep', { pattern: 'NEEDLE' })).content[0].text, 'large.log:1:NEEDLE');
});

test('buildPiModel defaults to multimodal across all 4 protocols and honors supportsVision: false', () => {
  for (const apiProtocol of [
    'anthropic-messages',
    'openai-completions',
    'openai-responses',
    'google-generative-ai',
  ] as const) {
    const m = buildPiModel({ apiProtocol, modelName: 'test-model', usingLlmRouter: true, role: 'main', baseUrl: 'http://127.0.0.1:1' });
    assert.deepEqual(m.input, ['text', 'image'], apiProtocol);
    const disabled = buildPiModel({
      apiProtocol, modelName: 'test-model', usingLlmRouter: true, role: 'main', baseUrl: 'http://127.0.0.1:1', supportsVision: false,
    });
    assert.deepEqual(disabled.input, ['text'], apiProtocol);
  }
});

test('createProtocolStreamFn tries multimodal first, falls back once on vision rejection, and skips non-vision errors', async () => {
  const imageCtx: Context = {
    messages: [{
      role: 'user',
      content: [
        { type: 'text', text: '看看这张图' },
        { type: 'image', data: TINY_PNG.toString('base64'), mimeType: 'image/png' },
      ],
      timestamp: Date.now(),
    }],
  };
  const model = buildPiModel({
    apiProtocol: 'anthropic-messages', modelName: 'deepseek-flash', usingLlmRouter: true, role: 'main', baseUrl: 'http://mock.invalid',
  });

  // 1. Multimodal endpoint succeeds in 1 call
  let calls = 0;
  let downgraded = false;
  const okStreamFn = createProtocolStreamFn({
    apiKey: 'tok',
    maxRetries: 0,
    fetchFn: async () => {
      calls++;
      return makeAnthropicTextSSE('我看到了图片');
    },
    isVisionDowngraded: () => downgraded,
    onVisionDowngraded: () => { downgraded = true; },
  });
  const okRes = await okStreamFn(model, imageCtx, {}).result();
  assert.equal(calls, 1);
  assert.equal(downgraded, false);
  assert.equal(okRes.stopReason, 'stop');

  // 2. Non-multimodal endpoint returns 400 image unsupported -> retries transparently once with distinct req id
  const seenReqIds: string[] = [];
  const seenBodies: string[] = [];
  let httpErrorCalled = false;
  let downgradedFlag = false;
  const fbStreamFn = createProtocolStreamFn({
    apiKey: 'tok',
    maxRetries: 0,
    fetchFn: async (input, init) => {
      const headers = new Headers(input instanceof Request ? input.headers : undefined);
      if (init?.headers) new Headers(init.headers).forEach((v, k) => headers.set(k, v));
      seenReqIds.push(headers.get(KUBEA_REQUEST_ID_HEADER) ?? '');
      const bodyStr = typeof init?.body === 'string' ? init.body : '';
      seenBodies.push(bodyStr);
      if (seenBodies.length === 1) {
        return new Response(JSON.stringify({ type: 'error', error: { type: 'invalid_request_error', message: "unknown variant 'image', expected 'text'" } }), {
          status: 400, headers: { 'content-type': 'application/json' },
        });
      }
      return makeAnthropicTextSSE('当前模型不支持识图');
    },
    onHttpError: () => { httpErrorCalled = true; },
    isVisionDowngraded: () => downgradedFlag,
    onVisionDowngraded: () => { downgradedFlag = true; },
  });
  const fbRes = await fbStreamFn(model, imageCtx, {}).result();
  assert.equal(seenBodies.length, 2);
  assert.equal(downgradedFlag, true);
  assert.equal(httpErrorCalled, false);
  assert.notEqual(seenReqIds[0], seenReqIds[1]);
  assert.equal(seenBodies[0].includes('"type":"image"'), true);
  assert.equal(seenBodies[1].includes('"type":"image"'), false);
  assert.match(seenBodies[1], /\[图片拦截：当前模型（deepseek-flash）/);
  assert.equal(fbRes.stopReason, 'stop');

  // 3. Subsequent call with isVisionDowngraded() === true skips attempt 1 directly
  const res2 = await fbStreamFn(model, imageCtx, {}).result();
  assert.equal(seenBodies.length, 3);
  assert.equal(seenBodies[2].includes('"type":"image"'), false);
  assert.equal(res2.stopReason, 'stop');

  // 4. Non-vision errors never trigger vision downgrade
  for (const [status, msg] of [
    [401, 'invalid api key'],
    [429, 'rate limit exceeded'],
    [500, 'internal server error'],
    [400, 'maximum context length exceeded'],
  ] as const) {
    assert.equal(isVisionRejectionError(status, msg), false, `${status} ${msg}`);
  }
  assert.equal(isVisionRejectionError(400, '不支持图片输入'), true);
  assert.equal(isVisionRejectionError(400, 'expected a string', 'anthropic-messages'), false);
  assert.equal(isVisionRejectionError(400, 'expected a string', 'openai-completions'), true);
  assert.equal(isVisionRejectionError(400, 'Failed to deserialize: messages[0].content: invalid type: sequence, expected a string'), true);

  // 5. Async iterator path also works cleanly on fallback
  let fbCalled = 0;
  const iterWrapped = wrapStreamWithVisionFallback({
    attempt1: makeFakeStream(makeAssistantMsg({ stopReason: 'error', errorMessage: 'image input is not supported' }), 400),
    getAttempt1Status: () => 400,
    flushAttempt1HttpError: () => { assert.fail('must not flush attempt1 error on fallback'); },
    onDowngrade: () => { fbCalled++; },
    dispatchFallback: () => makeFakeStream(makeAssistantMsg({ text: '降级成功', stopReason: 'stop' })),
  });
  const events: string[] = [];
  for await (const ev of iterWrapped) events.push(ev.type);
  assert.equal(fbCalled, 1);
  assert.ok(events.includes('done'));
});

test('StepCommitter strips NUL chars and keeps step entries under 3.5 MiB without mutating in-memory messages', async () => {
  assert.deepEqual(stripNulCharsDeep({ a: 'x\u0000y', b: ['1\u00002', { c: '\u0000z' }] }), { a: 'xy', b: ['12', { c: 'z' }] });

  const captured: PiSessionEntry[][] = [];
  const committer = new StepCommitter({
    sessionStore: {
      mode: 'local',
      listEntries: async () => [],
      appendEntries: async (_s, _u, batch) => {
        captured.push(batch);
        return batch.length;
      },
    },
    sessionId: 's-img-1',
    sdkSessionId: 'pi:s-img-1',
    effectiveUserId: 'u-1',
    turnId: 't-1',
    initialParentId: '',
    initialMaxSeq: 0,
    contextLength: 0,
    mainModel: { name: 'm', provider: 'anthropic', api: 'anthropic-messages' },
    thinkingDisplay: 'summarized',
  });

  const bigB64 = 'A'.repeat(2_000_000);
  const inMemoryToolMsgs = [
    { role: 'toolResult', toolCallId: 'tc1', toolName: 'Read', content: [{ type: 'text', text: 'hdr\u0000ok' }, { type: 'image', data: bigB64, mimeType: 'image/png' }], isError: false, timestamp: Date.now() },
    { role: 'toolResult', toolCallId: 'tc2', toolName: 'Read', content: [{ type: 'text', text: 'second' }, { type: 'image', data: bigB64, mimeType: 'image/png' }], isError: false, timestamp: Date.now() },
  ];

  await committer.commitStep({ allTurnMessages: inMemoryToolMsgs, stepId: 's1' });
  assert.equal(captured.length, 1);
  const serialized = JSON.stringify(captured[0]);
  assert.ok(Buffer.byteLength(serialized, 'utf8') <= STEP_COMMIT_PERSIST_SOFT_LIMIT_BYTES);
  assert.equal(serialized.includes('\\u0000'), false);
  assert.match(serialized, /图片数据已省略持久化/);
  // In-memory messages MUST NOT be mutated!
  assert.equal((inMemoryToolMsgs[0].content[1] as { type: string; data: string }).data.length, 2_000_000);
  assert.equal((inMemoryToolMsgs[1].content[1] as { type: string; data: string }).data.length, 2_000_000);
});

test('estimateMessageTokens and pruneContextMessagesL1 treat image blocks as ~1600 tokens, not base64 length', async () => {
  const bigImgB64 = Buffer.alloc(700 * 1024, 0x42).toString('base64');
  const imgMsg = {
    role: 'toolResult' as const,
    toolCallId: 'tc-img',
    toolName: 'Read',
    content: [
      { type: 'text' as const, text: '[已读取图片文件] ./uploads/a.png (image/png, 700 KiB)' },
      { type: 'image' as const, data: bigImgB64, mimeType: 'image/png' },
    ],
    isError: false,
    timestamp: Date.now(),
  };

  const est = estimateMessageTokens(imgMsg);
  assert.ok(est >= IMAGE_BLOCK_TOKEN_ESTIMATE && est < IMAGE_BLOCK_TOKEN_ESTIMATE + 200, `got ${est}`);
  assert.equal(estimateMessageTokens({
    ...imgMsg, content: [...imgMsg.content, { type: 'image', data: 'AA==', mimeType: 'image/png' }],
  }), est + IMAGE_BLOCK_TOKEN_ESTIMATE);

  const archivedInputs: string[] = [];
  const pruned = await pruneContextMessagesL1(
    [
      imgMsg,
      { role: 'assistant' as const, content: [{ type: 'text' as const, text: 'ok1' }], api: 'anthropic-messages', provider: 'anthropic', model: 'm', usage: { input: 10, output: 5, cacheRead: 0, cacheWrite: 0, totalTokens: 15, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } }, stopReason: 'stop' as const, timestamp: 1 },
      { role: 'assistant' as const, content: [{ type: 'text' as const, text: 'ok2' }], api: 'anthropic-messages', provider: 'anthropic', model: 'm', usage: { input: 10, output: 5, cacheRead: 0, cacheWrite: 0, totalTokens: 15, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } }, stopReason: 'stop' as const, timestamp: 2 },
    ],
    {
      contextWindow: 128_000,
      protectRecentSteps: 2,
      archiveBeforePrune: async (_tool, content) => {
        archivedInputs.push(content);
        return 'ref-1';
      },
    },
  );
  // Overflow risk MUST be false for a single 700 KiB image in 128k window
  assert.equal(pruned.decision.overflow_risk, false);
  // Raw base64 MUST NEVER be passed to archiveBeforePrune
  assert.equal(archivedInputs.some((s) => s.includes(bigImgB64.slice(0, 64))), false);
  assert.equal(pruned.decision.pruned_count, 1);
  assert.match(JSON.stringify(pruned.messages[0].content), /含 1 张图片/);
});

test('createPiHarness attaches PNG directly in user message, preserves image across output-compressor, and enforces confinement', async (t) => {
  const wsBase = mkdtempSync(join(tmpdir(), 'pi-e2e-ws-'));
  const sessBase = mkdtempSync(join(tmpdir(), 'pi-e2e-sess-'));
  const prevWsBase = config.workspaceBase;
  const prevCfgDir = config.claudeConfigDir;
  config.workspaceBase = wsBase;
  config.claudeConfigDir = join(wsBase, '.claude-cfg');
  t.after(() => {
    config.workspaceBase = prevWsBase;
    config.claudeConfigDir = prevCfgDir;
    rmSync(wsBase, { recursive: true, force: true });
    rmSync(sessBase, { recursive: true, force: true });
  });

  const userWs = resolveUserWorkspacePath(wsBase, 'w1', 'u-1', { allowLegacyRoot: false });
  mkdirSync(join(userWs, 'uploads'), { recursive: true });
  writeFileSync(join(userWs, 'uploads', 'shot.png'), TINY_PNG);
  writeFileSync(join(wsBase, 'escape.png'), TINY_PNG);

  const sessionStore = createLocalSessionStore(sessBase);
  const seenContexts: Context[] = [];
  let turnStep = 0;

  const harness = createPiHarness({
    sessionStore,
    resolveK8sMcp: async () => null,
    mcpBridge: {
      prepareTurn: async () => ({ tools: [], kubeaToolCount: 0, k8sToolCount: 0, close: async () => {} }),
      clearCache: () => {},
      cachedEntryCount: () => 0,
    },
    streamFnFactory: () => (_model, ctx) => {
      seenContexts.push(ctx);
      turnStep += 1;
      if (turnStep === 1) {
        return makeFakeStream(makeAssistantMsg({
          toolCalls: [{ id: 'tc-read-1', name: 'Read', arguments: { file_path: 'uploads/shot.png' } }],
        }));
      }
      return makeFakeStream(makeAssistantMsg({ text: '已分析图片' }));
    },
  });

  const events: SseEvent[] = [];
  await harness.runTurn(
    {
      session_id: 's-e2e-img',
      turn_id: 't-e2e-1',
      sdk_session_id: 'pi:e2e-img-1',
      user_id: 'u-1',
      workspace_id: 'w1',
      message: '请求下这个',
      attachments: [
        { path: 'uploads/shot.png', size: TINY_PNG.length, mime: 'image/png' },
        { path: '../escape.png', size: TINY_PNG.length, mime: 'image/png' },
      ],
      execution_scope: { user_id: 'u-1', allow_platform_shell: false, allow_memory_write: false },
    },
    (e) => events.push(e),
    new AbortController().signal,
  );

  // 1. User message directly includes shot.png as ImageContent, and does NOT inline ../escape.png
  const firstUserMsg = seenContexts[0].messages.find((m) => m.role === 'user');
  assert.ok(firstUserMsg && Array.isArray(firstUserMsg.content));
  const userImgBlocks = firstUserMsg.content.filter((b) => b.type === 'image');
  assert.equal(userImgBlocks.length, 1);
  assert.equal(userImgBlocks[0].mimeType, 'image/png');

  // 2. After Read tool call, output-compressor preserved the ImageContent in toolResult on step 2!
  const toolResultMsg = seenContexts[1].messages.find((m) => m.role === 'toolResult');
  assert.ok(toolResultMsg && Array.isArray(toolResultMsg.content));
  assert.equal(toolResultMsg.content.some((b) => b.type === 'image'), true);

  // 3. Turn completed with done (NO session_storage_failed!)
  assert.ok(events.some((e) => e.event === 'done'), `events: ${events.map((e) => e.event).join(',')}`);
  assert.equal(events.some((e) => e.event === 'error'), false);

  // 4. Persisted history reload shows clean preview text with ZERO base64 leak
  const persisted = await sessionStore.listEntries('pi:e2e-img-1', 'u-1');
  const history = entriesToHistoryMessages(persisted);
  const histJson = JSON.stringify(history);
  assert.equal(histJson.includes(TINY_PNG.toString('base64')), false);
  assert.match(histJson, /\[已读取图片文件\] uploads\/shot\.png/);
});

test('Review regressions: fallback iterator error isolation, bomb cap, NUL keys/compaction/terminal, Grep >8 KiB NUL, image-only preview, compaction summary tag', async (t) => {
  const ws = mkdtempSync(join(tmpdir(), 'pi-media-reg-'));
  const cfgDir = mkdtempSync(join(tmpdir(), 'pi-media-reg-cfg-'));
  t.after(() => {
    rmSync(ws, { recursive: true, force: true });
    rmSync(cfgDir, { recursive: true, force: true });
  });

  // 1. wrapStreamWithVisionFallback MUST NOT flush attempt 1 error when attempt 2 fails via iterator
  let attempt1Flushed = 0;
  const wrappedFail2 = wrapStreamWithVisionFallback({
    attempt1: makeFakeStream(makeAssistantMsg({ stopReason: 'error', errorMessage: 'image input is not supported' }), 400),
    getAttempt1Status: () => 400,
    flushAttempt1HttpError: () => { attempt1Flushed += 1; },
    onDowngrade: () => {},
    dispatchFallback: () => makeFakeStream(makeAssistantMsg({ stopReason: 'error', errorMessage: 'upstream 500' }), 500),
  });
  const evTypes: string[] = [];
  for await (const ev of wrappedFail2) evTypes.push(ev.type);
  assert.ok(evTypes.includes('error'));
  assert.equal(attempt1Flushed, 0);

  // 2. Decompression bomb PNG (20000x20000 > MAX_IMAGE_PIXELS) rejected even when tiny on disk & compressor returns null
  const bombPng = Buffer.from(TINY_PNG);
  bombPng.writeUInt32BE(20000, 16);
  bombPng.writeUInt32BE(20000, 20);
  writeFileSync(join(ws, 'bomb.png'), bombPng);

  // 3. File with NUL byte AFTER 8 KiB must be skipped by Grep
  const lateNul = Buffer.concat([Buffer.alloc(12 * 1024, 0x61), Buffer.from('NEEDLE\x00TAIL\n')]);
  writeFileSync(join(ws, 'late-nul.log'), lateNul);
  writeFileSync(join(ws, 'clean.log'), 'NEEDLE_OK\n');

  const tools = createBuiltinTools({
    workspaceCwd: ws,
    claudeConfigDir: cfgDir,
    allowPlatformShell: false,
    allowMemoryWrite: false,
    restricted: true,
    builtinToolsAccess: 'full',
    compressImageFn: async () => null,
  });
  const bombRes = await tools.find((x) => x.name === 'Read')!.execute('bomb', { file_path: 'bomb.png' });
  assert.equal(bombRes.content.length, 1);
  assert.equal(bombRes.content[0].type, 'text');
  assert.match(bombRes.content[0].text, /\[图片拦截\].*像素尺寸过大/);

  const grepRes = await tools.find((x) => x.name === 'Grep')!.execute('gnul', { pattern: 'NEEDLE' });
  const grepText = grepRes.content[0].type === 'text' ? grepRes.content[0].text : '';
  assert.match(grepText, /clean\.log:1:NEEDLE_OK/);
  assert.equal(grepText.includes('late-nul.log'), false);

  // 4. stripNulCharsDeep strips NUL from object keys; StepCommitter strips NUL from compaction & turn_terminal
  assert.deepEqual(stripNulCharsDeep({ ['k\u0000ey']: 'v\u0000al' }), { key: 'val' });
  const persistedSteps: PiSessionEntry[][] = [];
  const committer = new StepCommitter({
    sessionStore: {
      mode: 'local',
      listEntries: async () => [],
      appendEntries: async (_s, _u, batch) => {
        persistedSteps.push(batch);
        return batch.length;
      },
    },
    sessionId: 's-nul-meta',
    sdkSessionId: 'pi:s-nul-meta',
    effectiveUserId: 'u-1',
    turnId: 't-nul-1',
    initialParentId: '',
    initialMaxSeq: 0,
    contextLength: 0,
    mainModel: { name: 'm', provider: 'anthropic', api: 'anthropic-messages' },
    thinkingDisplay: 'summarized',
  });
  await committer.commitStep({
    allTurnMessages: [{ role: 'user', content: 'hi', timestamp: 1 }],
    pendingCompaction: { summary: 'comp\u0000ok', ['bad\u0000k']: 'v\u00001' },
    finalize: { status: 'error', reason: 'fail\u0000reason' },
  });
  const stepJson = JSON.stringify(persistedSteps[0]);
  assert.equal(stepJson.includes('\\u0000'), false);
  assert.match(stepJson, /compok/);
  assert.match(stepJson, /failreason/);
  assert.match(stepJson, /"badk":"v1"/);

  // 5. Image-only toolResult preview fallback in streamMapper & sessionTree without base64 leak
  const mappedEvents: SseEvent[] = [];
  const mapper = createPiStreamMapper({
    emit: (e) => mappedEvents.push(e),
    sessionId: 's-prev',
    sdkSessionId: 'pi:s-prev',
    model: 'm',
    workspaceCwd: ws,
  });
  mapper.handleEvent({
    type: 'tool_execution_end',
    toolCallId: 'tc-img-only',
    toolName: 'Read',
    result: { content: [{ type: 'image', data: TINY_PNG.toString('base64'), mimeType: 'image/png' }] },
    isError: false,
  } as never);
  const endEv = mappedEvents.find((e) => e.event === 'tool_call_result');
  assert.equal((endEv?.data as { preview?: string }).preview, '[图片内容]');
  assert.equal(JSON.stringify(endEv).includes(TINY_PNG.toString('base64')), false);

  const histOnly = entriesToHistoryMessages([{
    session_id: 'pi:s-prev',
    user_id: 'u-1',
    entry_id: 'e-1',
    parent_id: '',
    seq: 1,
    entry_type: 'message',
    payload: {
      role: 'toolResult',
      toolCallId: 'tc-img-only',
      toolName: 'Read',
      isError: false,
      content: [{ type: 'image', data: TINY_PNG.toString('base64'), mimeType: 'image/png' }],
    },
    created_at: new Date().toISOString(),
  }]);
  assert.equal(histOnly[0].results[0].preview, '[图片内容]');
  assert.equal(JSON.stringify(histOnly).includes(TINY_PNG.toString('base64')), false);

  // 6. compactMessagesIfNeeded tags image blocks with [含 1 张图片] and never leaks base64
  const b64 = Buffer.alloc(1024, 0x41).toString('base64');
  let capturedTranscript = '';
  const compactRes = await compactMessagesIfNeeded(
    [
      {
        role: 'user',
        content: [
          { type: 'text', text: '请看这张截图' },
          { type: 'image', data: b64, mimeType: 'image/png' },
        ],
        timestamp: 1,
      },
      { role: 'assistant', content: [{ type: 'text', text: '收到' }], api: 'anthropic-messages', provider: 'anthropic', model: 'm', usage: { input: 10, output: 5, cacheRead: 0, cacheWrite: 0, totalTokens: 15, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } }, stopReason: 'stop', timestamp: 2 },
      { role: 'user', content: '继续分析', timestamp: 3 },
      { role: 'assistant', content: [{ type: 'text', text: '完成' }], api: 'anthropic-messages', provider: 'anthropic', model: 'm', usage: { input: 10, output: 5, cacheRead: 0, cacheWrite: 0, totalTokens: 15, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } }, stopReason: 'stop', timestamp: 4 },
    ],
    {
      contextWindow: 8000,
      force: true,
      summarize: async (transcript) => {
        capturedTranscript = transcript;
        return '摘要完成';
      },
    },
  );
  assert.equal(compactRes.compacted, true);
  assert.match(capturedTranscript, /\[含 1 张图片\]/);
  assert.equal(capturedTranscript.includes(b64.slice(0, 32)), false);
});
