import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { existsSync, lstatSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { crc32, deflateRawSync, gunzipSync, gzipSync } from 'node:zlib';
import { authorizeSidecarRequest, createFilesApiHandler, formatContentDisposition, isLoopbackAddress } from '../src/filesApi.ts';

function linkDir(target: string, linkPath: string): void {
  symlinkSync(target, linkPath, process.platform === 'win32' ? 'junction' : 'dir');
}

function makeZip(entries: Array<{ name: string; content: string | Buffer; deflate?: boolean; symlink?: boolean }>): Buffer {
  const locals: Buffer[] = [];
  const centrals: Buffer[] = [];
  let offset = 0;

  for (const e of entries) {
    const nameBuf = Buffer.from(e.name, 'utf8');
    const raw = Buffer.isBuffer(e.content) ? e.content : Buffer.from(e.content, 'utf8');
    const method = e.deflate ? 8 : 0;
    const comp = e.deflate ? deflateRawSync(raw) : raw;
    const crc = crc32(raw);

    const local = Buffer.alloc(30 + nameBuf.length);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(20, 4);
    local.writeUInt16LE(0x800, 6);
    local.writeUInt16LE(method, 8);
    local.writeUInt32LE(crc, 14);
    local.writeUInt32LE(comp.length, 18);
    local.writeUInt32LE(raw.length, 22);
    local.writeUInt16LE(nameBuf.length, 26);
    nameBuf.copy(local, 30);
    locals.push(local, comp);

    const cd = Buffer.alloc(46 + nameBuf.length);
    cd.writeUInt32LE(0x02014b50, 0);
    cd.writeUInt16LE(0x031e, 4);
    cd.writeUInt16LE(20, 6);
    cd.writeUInt16LE(0x800, 8);
    cd.writeUInt16LE(method, 10);
    cd.writeUInt32LE(crc, 16);
    cd.writeUInt32LE(comp.length, 20);
    cd.writeUInt32LE(raw.length, 24);
    cd.writeUInt16LE(nameBuf.length, 28);
    const posixMode = e.symlink ? 0o120777 : 0o100644;
    cd.writeUInt32LE((posixMode << 16) >>> 0, 38);
    cd.writeUInt32LE(offset, 42);
    nameBuf.copy(cd, 46);
    centrals.push(cd);

    offset += local.length + comp.length;
  }

  const cdBuf = Buffer.concat(centrals);
  const eocd = Buffer.alloc(22);
  eocd.writeUInt32LE(0x06054b50, 0);
  eocd.writeUInt16LE(entries.length, 10);
  eocd.writeUInt16LE(entries.length, 12 - 2);
  eocd.writeUInt32LE(cdBuf.length, 12);
  eocd.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, cdBuf, eocd]);
}

function makeTarGz(entries: Array<{ name: string; content: string | Buffer; typeflag?: string }>): Buffer {
  const blocks: Buffer[] = [];
  for (const e of entries) {
    const raw = Buffer.isBuffer(e.content) ? e.content : Buffer.from(e.content, 'utf8');
    const hdr = Buffer.alloc(512);
    Buffer.from(e.name, 'utf8').subarray(0, 100).copy(hdr, 0);
    hdr.write('000644 \x00', 100, 'ascii');
    hdr.write('000000 \x00000000 \x00', 108, 'ascii');
    hdr.write(`${raw.length.toString(8).padStart(11, '0')}\x00`, 124, 'ascii');
    hdr.write('00000000000\x00', 136, 'ascii');
    hdr.fill(0x20, 148, 156);
    hdr.write(e.typeflag ?? '0', 156, 1, 'ascii');
    hdr.write('ustar\x0000', 257, 8, 'ascii');
    let sum = 0;
    for (let i = 0; i < 512; i++) sum += hdr[i];
    hdr.write(`${sum.toString(8).padStart(6, '0')}\x00 `, 148, 'ascii');
    blocks.push(hdr);
    if (raw.length > 0 && (e.typeflag ?? '0') === '0') {
      const pad = (512 - (raw.length % 512)) % 512;
      blocks.push(raw, Buffer.alloc(pad));
    }
  }
  blocks.push(Buffer.alloc(1024));
  return gzipSync(Buffer.concat(blocks));
}

function listTarEntries(tarGzBuf: Buffer): Array<{ name: string; type: string; content: string }> {
  const tar = gunzipSync(tarGzBuf);
  const out: Array<{ name: string; type: string; content: string }> = [];
  let offset = 0;
  let paxPath: string | null = null;
  while (offset + 512 <= tar.length) {
    const hdr = tar.subarray(offset, offset + 512);
    if (hdr.every((b) => b === 0)) break;
    const str = (a: number, b: number) => {
      const s = hdr.subarray(a, b);
      const nul = s.indexOf(0);
      return (nul >= 0 ? s.subarray(0, nul) : s).toString('utf8');
    };
    const size = Number.parseInt(str(124, 136).trim() || '0', 8);
    const type = String.fromCharCode(hdr[156] || 0x30);
    const data = tar.subarray(offset + 512, offset + 512 + size);
    offset += 512 + Math.ceil(size / 512) * 512;
    if (type === 'x') {
      for (const line of data.toString('utf8').split('\n')) {
        const eq = line.indexOf('=');
        if (eq > 0 && line.slice(line.indexOf(' ') + 1, eq) === 'path') paxPath = line.slice(eq + 1);
      }
      continue;
    }
    const name = paxPath ?? str(0, 100);
    paxPath = null;
    out.push({ name, type, content: type === '0' ? data.toString('utf8') : '' });
  }
  return out;
}

async function withTestServer(
  token: string,
  fn: (ctx: { baseUrl: string; workspaceBase: string; claudeDir: string; outsideDir: string }) => Promise<void>,
): Promise<void> {
  const root = mkdtempSync(join(tmpdir(), 'kubea-files-api-'));
  const workspaceBase = join(root, 'workspaces');
  const claudeDir = join(root, 'claude');
  const outsideDir = join(root, 'outside');
  mkdirSync(workspaceBase, { recursive: true });
  mkdirSync(claudeDir, { recursive: true });
  mkdirSync(outsideDir, { recursive: true });
  writeFileSync(join(outsideDir, 'secret.txt'), 'TOP_SECRET', 'utf8');

  const handler = createFilesApiHandler({ workspaceBase, claudeConfigDir: claudeDir });
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url ?? '/', `http://${req.headers.host ?? 'localhost'}`);
    if (req.method === 'GET' && url.pathname === '/healthz') {
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ ok: true }));
      return;
    }
    if (!authorizeSidecarRequest(req, res, token)) return;
    if (await handler(req, res, url)) return;
    res.writeHead(404, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ error: 'not found' }));
  });

  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const addr = server.address();
  assert.ok(addr && typeof addr === 'object');
  const baseUrl = `http://127.0.0.1:${addr.port}`;
  try {
    await fn({ baseUrl, workspaceBase, claudeDir, outsideDir });
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
    rmSync(root, { recursive: true, force: true });
  }
}

test('isLoopbackAddress and authorizeSidecarRequest enforce fail-closed auth', () => {
  for (const okIp of ['127.0.0.1', '127.0.1.5', '::1', '[::1]', '0:0:0:0:0:0:0:1', '::ffff:127.0.0.1']) {
    assert.equal(isLoopbackAddress(okIp), true, `expected loopback: ${okIp}`);
  }
  for (const badIp of ['10.244.0.5', '192.168.1.155', '::ffff:10.0.0.1', 'fe80::1', '', undefined, null]) {
    assert.equal(isLoopbackAddress(badIp), false, `expected non-loopback: ${String(badIp)}`);
  }

  const mockReq = (remoteAddress: string | undefined, authorization?: string) =>
    ({ headers: authorization ? { authorization } : {}, socket: { remoteAddress } }) as unknown as http.IncomingMessage;
  const mockRes = () => {
    let status = 0;
    let body = '';
    const res = {
      headersSent: false,
      writeHead(s: number) { status = s; },
      end(chunk?: string) { body = chunk ?? ''; },
    } as unknown as http.ServerResponse;
    return { res, getStatus: () => status, getBody: () => body };
  };

  // Empty token: loopback allowed, non-loopback rejected
  const r1 = mockRes();
  assert.equal(authorizeSidecarRequest(mockReq('127.0.0.1'), r1.res, ''), true);
  const r2 = mockRes();
  assert.equal(authorizeSidecarRequest(mockReq('10.244.1.22'), r2.res, ''), false);
  assert.equal(r2.getStatus(), 401);
  const r3 = mockRes();
  assert.equal(authorizeSidecarRequest(mockReq(undefined), r3.res, ''), false);
  assert.equal(r3.getStatus(), 401);

  // Configured token: requires Bearer match even from loopback
  const r4 = mockRes();
  assert.equal(authorizeSidecarRequest(mockReq('127.0.0.1'), r4.res, 'secret-123'), false);
  assert.equal(r4.getStatus(), 401);
  const r5 = mockRes();
  assert.equal(authorizeSidecarRequest(mockReq('10.244.1.22', 'secret-123'), r5.res, 'secret-123'), false);
  assert.equal(r5.getStatus(), 401);
  const r6 = mockRes();
  assert.equal(authorizeSidecarRequest(mockReq('10.244.1.22', 'Bearer secret-123'), r6.res, 'secret-123'), true);
});

test('HTTP server rejects unauthenticated requests when token is set while keeping /healthz open', async () => {
  await withTestServer('tok-xyz', async ({ baseUrl }) => {
    const hz = await fetch(`${baseUrl}/healthz`);
    assert.equal(hz.status, 200);
    assert.equal((await fetch(`${baseUrl}/internal/memory/summary`)).status, 401);
    assert.equal(
      (await fetch(`${baseUrl}/internal/memory/summary`, { headers: { Authorization: 'Bearer wrong' } })).status,
      401,
    );
    assert.equal(
      (await fetch(`${baseUrl}/internal/memory/summary`, { headers: { Authorization: 'Bearer tok-xyz' } })).status,
      200,
    );
  });
});

test('Workspaces API supports list, read, write, upload, download, raw, mkdir, rename, archive, and delete', async () => {
  await withTestServer('', async ({ baseUrl, workspaceBase }) => {
    const wid = 'sess-abc123';
    // Non-existent workspace lists empty
    const emptyList = await (await fetch(`${baseUrl}/internal/workspaces/${wid}/list`)).json() as { path: string; entries: unknown[] };
    assert.equal(emptyList.path, '');
    assert.deepEqual(emptyList.entries, []);

    // Write top-level UTF-8 text file on fresh workspace
    const writeResp = await fetch(`${baseUrl}/internal/workspaces/${wid}/write`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ path: 'report.html', content: '<h1>诊断报告</h1>' }),
    });
    assert.equal(writeResp.status, 200);

    // Missing subdir fails 400 on write; mkdir creates subdir
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/workspaces/${wid}/write`, {
          method: 'PUT',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ path: 'missing/sub.txt', content: 'x' }),
        })
      ).status,
      400,
    );
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/workspaces/${wid}/mkdir`, {
          method: 'POST',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ path: 'logs/sub' }),
        })
      ).status,
      200,
    );

    // Multipart upload binary + text
    const fd = new FormData();
    fd.append('path', 'logs');
    fd.append('file', new File([Buffer.from([0x50, 0x4b, 0x00, 0x01, 0xff])], 'heap.bin'));
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/upload`, { method: 'POST', body: fd })).status, 200);

    // Write shell history file (must be hidden from list and archive)
    writeFileSync(join(workspaceBase, wid, '.kubea-shell-history.jsonl'), '{"cmd":"ls"}\n');

    const listed = await (await fetch(`${baseUrl}/internal/workspaces/${wid}/list`)).json() as {
      entries: Array<{ name: string; path: string; is_dir: boolean }>;
    };
    assert.deepEqual(listed.entries.map((e) => [e.name, e.is_dir]), [
      ['logs', true],
      ['report.html', false],
    ]);

    // Read text, binary, and truncated >1MiB UTF-8
    const readText = await (await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=report.html`)).json() as {
      content: string; truncated: boolean; binary: boolean;
    };
    assert.equal(readText.content, '<h1>诊断报告</h1>');
    assert.equal(readText.truncated, false);
    assert.equal(readText.binary, false);

    const readBin = await (await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=logs/heap.bin`)).json() as {
      content: string; binary: boolean;
    };
    assert.equal(readBin.binary, true);
    assert.equal(readBin.content, '');

    // Split a 3-byte CJK character right across the 1 MiB preview boundary
    const bigBuf = Buffer.concat([Buffer.alloc(1024 * 1024 - 1, 0x61), Buffer.from('中', 'utf8'), Buffer.from('tail')]);
    writeFileSync(join(workspaceBase, wid, 'big-utf8.txt'), bigBuf);
    const readBig = await (await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=big-utf8.txt`)).json() as {
      content: string; truncated: boolean; binary: boolean;
    };
    assert.equal(readBig.truncated, true);
    assert.equal(readBig.binary, false);
    assert.equal(readBig.content.length, 1024 * 1024 - 1);

    // Raw serves Content-Type + CSP sandbox
    const rawResp = await fetch(`${baseUrl}/internal/workspaces/${wid}/raw?path=report.html`);
    assert.equal(rawResp.status, 200);
    assert.match(rawResp.headers.get('content-type') ?? '', /^text\/html/);
    assert.match(rawResp.headers.get('content-security-policy') ?? '', /^sandbox /);
    assert.equal(rawResp.headers.get('x-content-type-options'), 'nosniff');
    assert.equal(await rawResp.text(), '<h1>诊断报告</h1>');

    // Download single file & archive directory (skipping shell history)
    const dlFile = await fetch(`${baseUrl}/internal/workspaces/${wid}/download?path=report.html`);
    assert.equal(dlFile.status, 200);
    assert.match(dlFile.headers.get('content-disposition') ?? '', /attachment; filename="report\.html"/);

    const arcResp = await fetch(`${baseUrl}/internal/workspaces/${wid}/archive?path=logs`);
    assert.equal(arcResp.status, 200);
    const arcEntries = listTarEntries(Buffer.from(await arcResp.arrayBuffer()));
    assert.equal(arcEntries.some((e) => e.name === 'logs/heap.bin'), true);
    assert.equal(arcEntries.some((e) => e.name.includes('.kubea-shell-history')), false);

    // Rename, delete item, delete workspace
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/workspaces/${wid}/rename`, {
          method: 'POST',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ old_path: 'report.html', new_path: 'logs/final.html' }),
        })
      ).status,
      200,
    );
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=logs/final.html`)).status, 200);
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/item?path=logs/final.html`, { method: 'DELETE' })).status, 200);
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=logs/final.html`)).status, 404);
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}`, { method: 'DELETE' })).status, 200);
    assert.equal(existsSync(join(workspaceBase, wid)), false);
  });
});

test('Workspaces API blocks path traversal, invalid wid, and symlink escapes', async () => {
  await withTestServer('', async ({ baseUrl, workspaceBase, outsideDir }) => {
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/bad_id/list`)).status, 400);
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/..%2Foutside/list`)).status, 400);

    const wid = 'sec-ws1';
    const ws = join(workspaceBase, wid);
    mkdirSync(join(ws, 'safe'), { recursive: true });
    writeFileSync(join(ws, 'safe', 'ok.txt'), 'ok', 'utf8');
    linkDir(outsideDir, join(ws, 'escape-dir'));
    linkDir(join(ws, 'safe'), join(ws, 'in-link'));

    for (const badPath of ['../outside/secret.txt', '../../secret.txt', '/etc/passwd', '..\\secret.txt', 'escape-dir/secret.txt']) {
      assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=${encodeURIComponent(badPath)}`)).status, 400);
      assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/raw?path=${encodeURIComponent(badPath)}`)).status, 400);
      assert.equal(
        (
          await fetch(`${baseUrl}/internal/workspaces/${wid}/write`, {
            method: 'PUT',
            headers: { 'content-type': 'application/json' },
            body: JSON.stringify({ path: badPath, content: 'pwn' }),
          })
        ).status,
        400,
      );
    }

    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/list?path=escape-dir`)).status, 400);
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/workspaces/${wid}/mkdir`, {
          method: 'POST',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ path: 'escape-dir/newsub' }),
        })
      ).status,
      400,
    );
    assert.equal(existsSync(join(outsideDir, 'newsub')), false);

    // Archive skips symlinks while packing normal files; in-workspace symlink stays readable
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=in-link/ok.txt`)).status, 200);
    const arc = listTarEntries(Buffer.from(await (await fetch(`${baseUrl}/internal/workspaces/${wid}/archive`)).arrayBuffer()));
    assert.equal(arc.some((e) => e.name.includes('safe/ok.txt')), true);
    assert.equal(arc.some((e) => e.name.includes('escape-dir') || e.name.includes('in-link') || e.name.includes('secret.txt')), false);

    // Deleting through an escaping symlink must fail 400; deleting the symlink itself removes only the link
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/item?path=escape-dir/secret.txt`, { method: 'DELETE' })).status, 400);
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/item?path=escape-dir`, { method: 'DELETE' })).status, 200);
    assert.equal(existsSync(join(outsideDir, 'secret.txt')), true);
    assert.equal(readFileSync(join(outsideDir, 'secret.txt'), 'utf8'), 'TOP_SECRET');
  });
});

test('Memory API manages CLAUDE.md, topic files, settings toggles, and .md confinement', async () => {
  await withTestServer('', async ({ baseUrl, claudeDir }) => {
    writeFileSync(
      join(claudeDir, 'settings.json'),
      JSON.stringify({ autoMemoryDirectory: join(claudeDir, 'memory'), customCliKey: 42 }),
      'utf8',
    );

    const initSummary = await (await fetch(`${baseUrl}/internal/memory/summary`)).json() as {
      claude_md_exists: boolean;
      settings_toggles: { exists: boolean; auto_memory_enabled: boolean; auto_dream_enabled: boolean; raw_json?: string };
      files: unknown[];
    };
    assert.equal(initSummary.claude_md_exists, false);
    assert.equal(initSummary.settings_toggles.exists, true);
    assert.equal(initSummary.settings_toggles.auto_memory_enabled, true);
    assert.equal(initSummary.settings_toggles.auto_dream_enabled, false);
    assert.ok(initSummary.settings_toggles.raw_json?.includes('"customCliKey":42'));
    assert.deepEqual(initSummary.files, []);

    await fetch(`${baseUrl}/internal/memory/claude-md`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ content: '# Hard Rules' }),
    });
    assert.equal((await (await fetch(`${baseUrl}/internal/memory/claude-md`)).json() as { content: string }).content, '# Hard Rules');

    await fetch(`${baseUrl}/internal/memory/files/topic-oom.md`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ content: 'oom notes' }),
    });
    await fetch(`${baseUrl}/internal/memory/files/MEMORY.md`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ content: 'index' }),
    });
    const sum = await (await fetch(`${baseUrl}/internal/memory/summary`)).json() as {
      claude_md_exists: boolean;
      files: Array<{ name: string; index: boolean }>;
    };
    assert.equal(sum.claude_md_exists, true);
    assert.deepEqual(sum.files.map((f) => [f.name, f.index]), [
      ['MEMORY.md', true],
      ['topic-oom.md', false],
    ]);

    // Toggle update merges without clobbering autoMemoryDirectory / customCliKey
    const togglesResp = await fetch(`${baseUrl}/internal/memory/settings-toggles`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ auto_dream_enabled: true }),
    });
    assert.deepEqual(await togglesResp.json(), { exists: true, auto_memory_enabled: true, auto_dream_enabled: true });
    const rawSettings = JSON.parse(readFileSync(join(claudeDir, 'settings.json'), 'utf8')) as Record<string, unknown>;
    assert.equal(rawSettings.customCliKey, 42);
    assert.equal(rawSettings.autoDreamEnabled, true);

    // Strict .md basename confinement
    for (const bad of ['..%2FCLAUDE.md', 'a%2Fb.md', 'note.txt', '.hidden.md']) {
      assert.equal((await fetch(`${baseUrl}/internal/memory/files/${bad}`)).status, 400);
      assert.equal(
        (
          await fetch(`${baseUrl}/internal/memory/files/${bad}`, {
            method: 'PUT',
            headers: { 'content-type': 'application/json' },
            body: JSON.stringify({ content: 'x' }),
          })
        ).status,
        400,
      );
    }

    assert.equal((await fetch(`${baseUrl}/internal/memory/files/topic-oom.md`, { method: 'DELETE' })).status, 200);
    assert.equal((await fetch(`${baseUrl}/internal/memory/files/topic-oom.md`)).status, 404);

    // Corrupt settings.json aborts write rather than overwriting
    writeFileSync(join(claudeDir, 'settings.json'), '{broken', 'utf8');
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/memory/settings-toggles`, {
          method: 'PUT',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ auto_memory_enabled: false }),
        })
      ).status,
      422,
    );
    assert.equal(readFileSync(join(claudeDir, 'settings.json'), 'utf8'), '{broken');
  });
});

test('Skills API syncs builtins, manages files, and safely extracts zip/tar.gz uploads', async () => {
  await withTestServer('', async ({ baseUrl, claudeDir, outsideDir }) => {
    const obsoleteDir = join(claudeDir, 'skills', 'env-inspection');
    mkdirSync(obsoleteDir, { recursive: true });
    writeFileSync(join(obsoleteDir, 'SKILL.md'), 'old', 'utf8');

    const syncResp = await fetch(`${baseUrl}/internal/skills/sync-builtin`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        files: {
          'alert-triage/SKILL.md': '---\nname: alert-triage\ndescription: Triage guide\n---\nBody',
          'alert-triage/refs/checklist.md': '- check logs',
        },
        remove_obsolete: ['env-inspection'],
      }),
    });
    assert.equal(syncResp.status, 200);
    assert.equal(existsSync(obsoleteDir), false);

    // Create + read/write + list + cross-skill traversal blocked
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/skills`, {
          method: 'POST',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ name: 'custom-runbook', content: '---\nname: custom-runbook\n---\nHello' }),
        })
      ).status,
      200,
    );
    assert.equal(
      (await fetch(`${baseUrl}/internal/skills/custom-runbook/file?path=${encodeURIComponent('../alert-triage/SKILL.md')}`)).status,
      400,
    );

    // ZIP upload with deflate + single-root strip + __MACOSX skip + zip-symlink skip
    const zipFd = new FormData();
    zipFd.append('name', 'zip-skill');
    zipFd.append(
      'file',
      new File(
        [
          new Uint8Array(
            makeZip([
              { name: 'top/SKILL.md', content: '---\nname: zip-skill\ndescription: From ZIP\n---\n', deflate: true },
              { name: 'top/scripts/run.sh', content: 'echo ok', deflate: false },
              { name: 'top/badlink', content: '/etc/passwd', symlink: true },
              { name: '__MACOSX/._SKILL.md', content: 'junk' },
            ]),
          ),
        ],
        'zip-skill.zip',
      ),
    );
    assert.equal((await fetch(`${baseUrl}/internal/skills/upload`, { method: 'POST', body: zipFd })).status, 200);
    assert.equal(existsSync(join(claudeDir, 'skills', 'zip-skill', 'badlink')), false);
    assert.equal(
      (await (await fetch(`${baseUrl}/internal/skills/zip-skill/file?path=scripts/run.sh`)).json() as { content: string }).content,
      'echo ok',
    );

    // tar.gz upload with single-root strip + tar-symlink skip
    const tgzFd = new FormData();
    tgzFd.append('name', 'tgz-skill');
    tgzFd.append(
      'file',
      new File(
        [
          new Uint8Array(
            makeTarGz([
              { name: 'pkg/SKILL.md', content: '---\nname: tgz-skill\n---\nTGZ' },
              { name: 'pkg/evil-sym', content: '', typeflag: '2' },
            ]),
          ),
        ],
        'tgz-skill.tar.gz',
      ),
    );
    assert.equal((await fetch(`${baseUrl}/internal/skills/upload`, { method: 'POST', body: tgzFd })).status, 200);
    assert.equal(existsSync(join(claudeDir, 'skills', 'tgz-skill', 'evil-sym')), false);
    assert.equal(
      (await (await fetch(`${baseUrl}/internal/skills/tgz-skill/file`)).json() as { content: string }).content,
      '---\nname: tgz-skill\n---\nTGZ',
    );

    // Zip-slip and Tar-slip rejected atomically without writing anything
    const slipZipFd = new FormData();
    slipZipFd.append('name', 'evil-zip');
    slipZipFd.append(
      'file',
      new File([new Uint8Array(makeZip([{ name: '../../pwned.txt', content: 'nope' }]))], 'slip.zip'),
    );
    assert.equal((await fetch(`${baseUrl}/internal/skills/upload`, { method: 'POST', body: slipZipFd })).status, 400);
    assert.equal(existsSync(join(claudeDir, 'pwned.txt')), false);

    const slipTarFd = new FormData();
    slipTarFd.append('name', 'evil-tar');
    slipTarFd.append(
      'file',
      new File([new Uint8Array(makeTarGz([{ name: '/etc/evil.txt', content: 'nope' }]))], 'slip.tar.gz'),
    );
    assert.equal((await fetch(`${baseUrl}/internal/skills/upload`, { method: 'POST', body: slipTarFd })).status, 400);

    // Skill-dir symlink escape blocked
    linkDir(outsideDir, join(claudeDir, 'skills', 'linked-out'));
    assert.equal((await fetch(`${baseUrl}/internal/skills/linked-out/file?path=secret.txt`)).status, 400);
    assert.equal(lstatSync(join(claudeDir, 'skills', 'linked-out')).isSymbolicLink(), true);

    const listed = await (await fetch(`${baseUrl}/internal/skills/list`)).json() as {
      skills: Array<{ name: string; files: Array<{ path: string }> }>;
    };
    assert.equal(listed.skills.some((s) => s.name === 'zip-skill'), true);
    assert.equal(listed.skills.some((s) => s.name === 'linked-out'), false);

    // Single-entry archive with preserve_paths=1 must keep nested path (assets/logo.png)
    const preserveFd = new FormData();
    preserveFd.append('name', 'zip-skill');
    preserveFd.append('preserve_paths', '1');
    preserveFd.append(
      'file',
      new File([new Uint8Array(makeZip([{ name: 'assets/logo.png', content: 'PNGDATA' }]))], 'zip-skill.zip'),
    );
    assert.equal((await fetch(`${baseUrl}/internal/skills/upload`, { method: 'POST', body: preserveFd })).status, 200);
    assert.equal(existsSync(join(claudeDir, 'skills', 'zip-skill', 'assets', 'logo.png')), true);
    assert.equal(existsSync(join(claudeDir, 'skills', 'zip-skill', 'logo.png')), false);

    assert.equal((await fetch(`${baseUrl}/internal/skills/custom-runbook`, { method: 'DELETE' })).status, 200);
    assert.equal((await fetch(`${baseUrl}/internal/skills/custom-runbook/files`)).status, 404);
  });
});

test('Workspaces API formats RFC 5987 Content-Disposition for UTF-8/emoji names and handles aborted >2MB tar stream without leak or crash', async () => {
  const cd = formatContentDisposition('诊断日志🚀.tar.gz');
  assert.match(cd, /^attachment; filename="[^"]+"; filename\*=UTF-8''/);
  assert.equal(/[^\x20-\x7e]/.test(cd), false, 'HTTP header value must remain pure ASCII');
  assert.equal(cd.includes(encodeURIComponent('诊断日志🚀.tar.gz')), true);

  await withTestServer('', async ({ baseUrl, workspaceBase }) => {
    const wid = 'utf8-abort-ws';
    const utf8DirName = '诊断报告🎉';
    const utf8Dir = join(workspaceBase, wid, utf8DirName);
    mkdirSync(utf8Dir, { recursive: true });
    writeFileSync(join(utf8Dir, '中文结果.txt'), 'utf8-content-ok', 'utf8');

    // 1. Download directory and file with Chinese + emoji names: must return 200 with RFC 5987 header & UTF-8 PAX tar path
    const dlDirResp = await fetch(`${baseUrl}/internal/workspaces/${wid}/download?path=${encodeURIComponent(utf8DirName)}`);
    assert.equal(dlDirResp.status, 200);
    const dirCd = dlDirResp.headers.get('content-disposition') ?? '';
    assert.match(dirCd, /filename\*=UTF-8''/);
    assert.equal(dirCd.includes(encodeURIComponent(`${utf8DirName}.tar.gz`)), true);
    const entries = listTarEntries(Buffer.from(await dlDirResp.arrayBuffer()));
    assert.equal(entries.some((e) => e.name === `${utf8DirName}/中文结果.txt` && e.content === 'utf8-content-ok'), true);

    const dlSingleResp = await fetch(`${baseUrl}/internal/workspaces/${wid}/download?path=${encodeURIComponent(`${utf8DirName}/中文结果.txt`)}`);
    assert.equal(dlSingleResp.status, 200);
    assert.equal((dlSingleResp.headers.get('content-disposition') ?? '').includes(encodeURIComponent('中文结果.txt')), true);
    assert.equal(await dlSingleResp.text(), 'utf8-content-ok');

    // 2. Abort >2MB archive stream mid-transfer: server must not crash and workspace files must remain immediately deletable
    const bigDir = join(workspaceBase, wid, 'big-logs');
    mkdirSync(bigDir, { recursive: true });
    // Incompressible pattern so gzip still emits multi-MB output cleanly
    const chunk = Buffer.alloc(64 * 1024);
    for (let i = 0; i < chunk.length; i++) chunk[i] = (i * 131 + 17) & 0xff;
    for (let f = 0; f < 40; f++) {
      writeFileSync(join(bigDir, `part-${f}.bin`), chunk);
    }

    const u = new URL(`${baseUrl}/internal/workspaces/${wid}/archive?path=big-logs`);
    await new Promise<void>((resolve, reject) => {
      const req = http.get(u, (res) => {
        assert.equal(res.statusCode, 200);
        res.once('data', () => {
          req.destroy();
          resolve();
        });
        res.on('error', () => resolve());
      });
      req.on('error', () => resolve());
      setTimeout(() => reject(new Error('timed out waiting for first tar chunk')), 5000).unref();
    });

    await new Promise((r) => setTimeout(r, 100));
    // Subsequent HTTP call still works (no unhandledRejection crash) and workspace deletes cleanly (no leaked open file descriptors)
    const healthResp = await fetch(`${baseUrl}/healthz`);
    assert.equal(healthResp.status, 200);
    const delResp = await fetch(`${baseUrl}/internal/workspaces/${wid}`, { method: 'DELETE' });
    assert.equal(delResp.status, 200);
    assert.equal(existsSync(join(workspaceBase, wid)), false);
  });
});

test('Workspaces API isolates workspaces per X-Kubea-User-Id / user_id with legacy read fallback and blocks traversal', async () => {
  await withTestServer('', async ({ baseUrl, workspaceBase, outsideDir }) => {
    const wid = 'shared-wid';

    // 1. Write/upload/mkdir for u-alice (via X-Kubea-User-Id) and u-bob (via ?user_id=...)
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/workspaces/${wid}/write`, {
          method: 'PUT',
          headers: { 'content-type': 'application/json', 'X-Kubea-User-Id': 'u-alice' },
          body: JSON.stringify({ path: 'alice.txt', content: 'alice-secret' }),
        })
      ).status,
      200,
    );
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/workspaces/${wid}/mkdir?user_id=u-bob`, {
          method: 'POST',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ path: 'sub' }),
        })
      ).status,
      200,
    );
    const bobFd = new FormData();
    bobFd.append('path', 'sub');
    bobFd.append('file', new File([Buffer.from('bob-upload')], 'bob.txt'));
    assert.equal(
      (await fetch(`${baseUrl}/internal/workspaces/${wid}/upload?user_id=u-bob`, { method: 'POST', body: bobFd })).status,
      200,
    );

    assert.equal(existsSync(join(workspaceBase, 'users', 'u-alice', wid, 'alice.txt')), true);
    assert.equal(existsSync(join(workspaceBase, 'users', 'u-bob', wid, 'sub', 'bob.txt')), true);
    assert.equal(existsSync(join(workspaceBase, wid)), false, 'user-scoped writes must not touch legacy root');

    // 2. Alice and Bob cannot read, list, download, or archive each other's files
    const aliceList = await (
      await fetch(`${baseUrl}/internal/workspaces/${wid}/list`, { headers: { 'X-Kubea-User-Id': 'u-alice' } })
    ).json() as { entries: Array<{ name: string }> };
    assert.deepEqual(aliceList.entries.map((e) => e.name), ['alice.txt']);
    assert.equal(
      (await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=sub/bob.txt`, { headers: { 'X-Kubea-User-Id': 'u-alice' } })).status,
      404,
    );

    const bobDl = await fetch(`${baseUrl}/internal/workspaces/${wid}/download?path=sub/bob.txt&user_id=u-bob`);
    assert.equal(bobDl.status, 200);
    assert.equal(await bobDl.text(), 'bob-upload');
    const aliceArc = listTarEntries(
      Buffer.from(await (await fetch(`${baseUrl}/internal/workspaces/${wid}/archive`, { headers: { 'X-Kubea-User-Id': 'u-alice' } })).arrayBuffer()),
    );
    assert.equal(aliceArc.some((e) => e.name.endsWith('/alice.txt')), true);
    assert.equal(aliceArc.some((e) => e.name.includes('bob.txt')), false);

    // 3. Delete workspace for u-alice leaves u-bob intact
    assert.equal(
      (await fetch(`${baseUrl}/internal/workspaces/${wid}`, { method: 'DELETE', headers: { 'X-Kubea-User-Id': 'u-alice' } })).status,
      200,
    );
    assert.equal(existsSync(join(workspaceBase, 'users', 'u-alice', wid)), false);
    assert.equal(existsSync(join(workspaceBase, 'users', 'u-bob', wid, 'sub', 'bob.txt')), true);

    // 4. Legacy workspace read fallback for user without isolated dir, while writes still go to user-isolated dir
    const legacyWid = 'legacy-ws-1';
    mkdirSync(join(workspaceBase, legacyWid), { recursive: true });
    writeFileSync(join(workspaceBase, legacyWid, 'old.txt'), 'legacy-content', 'utf8');

    const legacyRead = await fetch(`${baseUrl}/internal/workspaces/${legacyWid}/read?path=old.txt`, {
      headers: { 'X-Kubea-User-Id': 'u-charlie' },
    });
    assert.equal(legacyRead.status, 200);
    assert.equal(((await legacyRead.json()) as { content: string }).content, 'legacy-content');
    assert.equal(
      (await fetch(`${baseUrl}/internal/workspaces/${legacyWid}/download?path=old.txt`, { headers: { 'X-Kubea-User-Id': 'u-charlie' } })).status,
      200,
    );
    const legacyArc = listTarEntries(
      Buffer.from(
        await (await fetch(`${baseUrl}/internal/workspaces/${legacyWid}/archive`, { headers: { 'X-Kubea-User-Id': 'u-charlie' } })).arrayBuffer(),
      ),
    );
    assert.equal(legacyArc.some((e) => e.name.endsWith('/old.txt')), true);

    assert.equal(
      (
        await fetch(`${baseUrl}/internal/workspaces/${legacyWid}/write`, {
          method: 'PUT',
          headers: { 'content-type': 'application/json', 'X-Kubea-User-Id': 'u-charlie' },
          body: JSON.stringify({ path: 'new.txt', content: 'isolated-write' }),
        })
      ).status,
      200,
    );
    assert.equal(existsSync(join(workspaceBase, legacyWid, 'new.txt')), true);
    assert.equal(existsSync(join(workspaceBase, 'users', 'u-charlie', legacyWid, 'new.txt')), false);

    // 5. Traversal & symlink defense on user_id
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/${wid}/list?user_id=bad%00id`)).status, 400);
    assert.equal(
      (await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=secret.txt&user_id=${encodeURIComponent('../../outside')}`)).status,
      404,
    );
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/workspaces/${wid}/write?user_id=${encodeURIComponent('../../outside')}`, {
          method: 'PUT',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ path: 'probe.txt', content: 'confined' }),
        })
      ).status,
      200,
    );
    assert.equal(existsSync(join(outsideDir, 'probe.txt')), false);

    // Symlink at users/<user> pointing outside workspaceBase must be blocked 400
    mkdirSync(join(workspaceBase, 'users'), { recursive: true });
    linkDir(outsideDir, join(workspaceBase, 'users', 'u-evil-link'));
    assert.equal(
      (await fetch(`${baseUrl}/internal/workspaces/${wid}/read?path=secret.txt`, { headers: { 'X-Kubea-User-Id': 'u-evil-link' } })).status,
      400,
    );
    assert.equal(
      (
        await fetch(`${baseUrl}/internal/workspaces/${wid}/write`, {
          method: 'PUT',
          headers: { 'content-type': 'application/json', 'X-Kubea-User-Id': 'u-evil-link' },
          body: JSON.stringify({ path: 'pwn.txt', content: 'nope' }),
        })
      ).status,
      400,
    );
    assert.equal(existsSync(join(outsideDir, 'pwn.txt')), false);

    // Reserved wid === 'users' rejected 400; DELETE removes both user and legacy workspace directories.
    assert.equal((await fetch(`${baseUrl}/internal/workspaces/users/list`)).status, 400);
    const delLegacy = await fetch(`${baseUrl}/internal/workspaces/${legacyWid}`, {
      method: 'DELETE',
      headers: { 'X-Kubea-User-Id': 'u-charlie' },
    });
    assert.equal(delLegacy.status, 200);
    assert.equal(existsSync(join(workspaceBase, legacyWid)), false);
  });
});
