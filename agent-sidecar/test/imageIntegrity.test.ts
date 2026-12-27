import assert from 'node:assert/strict';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { createReadTool } from '../src/harness/pi/builtinTools.ts';
import { prepareImageBufferForVision } from '../src/harness/pi/readFileMedia.ts';

// 1000×540 PNG cut off inside its first 4096-byte IDAT, just after a valid IHDR.
const cut = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAA+gAAAIcCAYAAABl14RfAAAQAElEQVR4AezdB4AURb7H8f/onRgRw2HOeuZ8Zj3zneE8PXPG', 'base64');
const samples = {
  'image/png': 'iVBORw0KGgoAAAANSUhEUgAAAAoAAAAUCAYAAAC07qxWAAAACXBIWXMAAAPoAAAD6AG1e1JrAAAAG0lEQVQokWNYH/ernBjMMKpw/WjwxI0mil/lAH4G8oDo4c77AAAAAElFTkSuQmCC',
  'image/gif': 'R0lGODlhAQABAIAAAExpcQAAACH5BAUAAAAALAAAAAABAAEAAAICTAEAOw==',
  'image/webp': 'UklGRhoAAABXRUJQVlA4TA4AAAAvAAAAAAcQEf0PRET/Aw==',
  'image/jpeg': '/9j/2wBDAAYEBQYFBAYGBQYHBwYIChAKCgkJChQODwwQFxQYGBcUFhYaHSUfGhsjHBYWICwgIyYnKSopGR8tMC0oMCUoKSj/wAALCAABAAEBAREA/8QAFAABAAAAAAAAAAAAAAAAAAAACP/EABQQAQAAAAAAAAAAAAAAAAAAAAD/2gAIAQEAAD8AKj//2Q==',
};

test('a truncated 72-byte PNG never reaches vision, compression or the Read image result', async (t) => {
  assert.equal(cut.length, 72);
  let compressed = false;
  const result = await prepareImageBufferForVision(cut, 'image/png', 'cut.png', {
    targetBytes: 32,
    compressImageFn: async () => { compressed = true; return null; },
  });
  assert.equal(result.kind, 'intercepted');
  assert.equal(result.reason, 'invalid_image');
  assert.equal(compressed, false);
  assert.match(result.text, /cut\.png.*(?:损坏|不完整).*重新上传/);
  assert.doesNotMatch(result.text, /不支持|切换模型/);
  const ws = mkdtempSync(join(tmpdir(), 'pi-cut-image-'));
  t.after(() => rmSync(ws, { recursive: true, force: true }));
  writeFileSync(join(ws, 'cut.png'), cut);
  const read = createReadTool({
    workspaceCwd: ws, claudeConfigDir: ws, allowPlatformShell: false,
    allowMemoryWrite: false, restricted: true, builtinToolsAccess: 'full',
  });
  const reply = await read.execute('read', { file_path: 'cut.png' });
  assert.deepEqual(reply.content, [{ type: 'text', text: result.text }]);
});

test('complete files can have trailing bytes, but truncated files are not inlined', async () => {
  for (const mime of Object.keys(samples) as (keyof typeof samples)[]) {
    const bytes = Buffer.from(samples[mime], 'base64');
    for (const buf of [bytes, Buffer.concat([bytes, Buffer.from('tail')])]) {
      const prepared = await prepareImageBufferForVision(buf, mime, 'file');
      assert.equal(prepared.kind, 'image', mime);
      assert.equal(prepared.data, buf.toString('base64'));
    }
    for (const length of [0, 12, Math.floor(bytes.length / 2), bytes.length - 1]) {
      const prepared = await prepareImageBufferForVision(bytes.subarray(0, length), mime, 'file');
      assert.equal(prepared.kind, 'intercepted', mime + ' ' + length);
      assert.equal(prepared.reason, 'invalid_image');
    }
  }
});

test('a PNG containing an IEND sequence inside a truncated IDAT is still incomplete', async () => {
  const original = Buffer.from(samples['image/png'], 'base64');
  const misleading = Buffer.concat([cut, original.subarray(-12)]);
  const result = await prepareImageBufferForVision(misleading, 'image/png', 'broken.png');
  assert.equal(result.kind, 'intercepted');
  assert.equal(result.reason, 'invalid_image');
});

test('reject damaged PNG data before compression, preserving the size limit for oversized uploads', async () => {
  const buf = Buffer.from(samples['image/png'], 'base64');
  buf[buf.indexOf('IDAT') + 6] ^= 1;
  const damaged = await prepareImageBufferForVision(buf, 'image/png', 'damaged.png');
  assert.equal(damaged.kind, 'intercepted');
  assert.equal(damaged.reason, 'invalid_image');
  const oversized = await prepareImageBufferForVision(buf, 'image/png', 'large.png', { maxBytes: 64 });
  assert.equal(oversized.kind, 'intercepted');
  assert.equal(oversized.reason, 'too_large');
});

test('a complete JPEG thumbnail in a metadata segment cannot hide a truncated primary scan', async () => {
  const jpeg = Buffer.from(samples['image/jpeg'], 'base64');
  const app = Buffer.from([0xff, 0xe1, 0x00, jpeg.length + 2]);
  const full = Buffer.concat([jpeg.subarray(0, 2), app, jpeg, jpeg.subarray(2)]);
  const good = await prepareImageBufferForVision(full, 'image/jpeg', 'full.jpg');
  assert.equal(good.kind, 'image');
  const damaged = await prepareImageBufferForVision(full.subarray(0, -2), 'image/jpeg', 'partial.jpg');
  assert.equal(damaged.kind, 'intercepted');
  assert.equal(damaged.reason, 'invalid_image');
});
