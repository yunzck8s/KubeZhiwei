import { platformPolicy } from './platformPolicy.ts';
import { createHash, timingSafeEqual } from 'node:crypto';
import { createReadStream, existsSync, lstatSync, realpathSync } from 'node:fs';
import { mkdir, open, readdir, readFile, rename, rm, stat, writeFile } from 'node:fs/promises';
import type http from 'node:http';
import { isIPv4, isIPv6 } from 'node:net';
import { basename, dirname, extname, join, posix, resolve, sep } from 'node:path';
import { PassThrough } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { crc32, createGzip, gunzipSync, inflateRawSync } from 'node:zlib';
import {
  SettingsHttpError,
  readSettingsToggles,
  seedSettingsFile,
  writeSettingsToggles,
  type SettingsTogglesResult,
} from './settingsStore.ts';
import { extractRequestUserId, sanitizeUserId } from './userConfigDir.ts';

export { seedSettingsFile };

const WID_RE = /^[a-zA-Z0-9-]+$/;
const SKILL_NAME_RE = /^[a-zA-Z0-9_-][a-zA-Z0-9._-]*$/;
const PREVIEW_MAX = 1024 * 1024;
const JSON_MAX = 8 * 1024 * 1024;
const UPLOAD_MAX = 32 * 1024 * 1024;
const ARCHIVE_MAX_FILES = 1000;
const ARCHIVE_MAX_FILE = 16 * 1024 * 1024;
const ARCHIVE_MAX_TOTAL = 64 * 1024 * 1024;
const SHELL_HISTORY_FILE = '.kubea-shell-history.jsonl';
const utf8Fatal = new TextDecoder('utf-8', { fatal: true });

const MIME_BY_EXT: Record<string, string> = {
  '.html': 'text/html; charset=utf-8', '.htm': 'text/html; charset=utf-8', '.css': 'text/css; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8', '.mjs': 'text/javascript; charset=utf-8', '.json': 'application/json; charset=utf-8',
  '.md': 'text/markdown; charset=utf-8', '.txt': 'text/plain; charset=utf-8', '.log': 'text/plain; charset=utf-8',
  '.csv': 'text/csv; charset=utf-8', '.yaml': 'text/yaml; charset=utf-8', '.yml': 'text/yaml; charset=utf-8',
  '.xml': 'application/xml; charset=utf-8', '.svg': 'image/svg+xml', '.png': 'image/png',
  '.jpg': 'image/jpeg', '.jpeg': 'image/jpeg', '.gif': 'image/gif', '.webp': 'image/webp', '.pdf': 'application/pdf',
};

export interface FilesApiOptions {
  workspaceBase: string;
  claudeConfigDir: string;
}

class HttpError extends Error {
  status: number;
  constructor(status: number, message: string) { super(message); this.status = status; }
}

function sendJson(res: http.ServerResponse, status: number, payload: unknown): void {
  if (res.headersSent) return;
  res.writeHead(status, { 'content-type': 'application/json' });
  res.end(JSON.stringify(payload));
}

function safeDecode(raw: string): string {
  try { return decodeURIComponent(raw); } catch { throw new HttpError(400, 'invalid URL encoding'); }
}

function mustString(val: unknown, field: string): string {
  if (typeof val !== 'string') throw new HttpError(400, `${field} must be a string`);
  return val;
}

export function isLoopbackAddress(remoteAddress: string | undefined | null): boolean {
  if (!remoteAddress) return false;
  const addr = remoteAddress.trim().toLowerCase().replace(/^\[(.*)\]$/, '$1').split('%')[0];
  if (isIPv4(addr)) return addr.startsWith('127.');
  if (!isIPv6(addr)) return false;
  try {
    const h = new URL(`http://[${addr}]`).hostname;
    return h === '[::1]' || /^\[::ffff:7f[0-9a-f]{2}:[0-9a-f]{1,4}\]$/.test(h);
  } catch { return false; }
}

const sha256 = (s: string) => createHash('sha256').update(s, 'utf8').digest();

export function hasValidBearerToken(req: http.IncomingMessage, configuredToken: string): boolean {
  const token = configuredToken.trim();
  if (!token) return false;
  const m = /^Bearer\s+(.+)$/i.exec((req.headers.authorization ?? '').trim());
  const got = m ? m[1].trim() : '';
  if (!got) return false;
  return timingSafeEqual(sha256(got), sha256(token));
}

export function authorizeSidecarRequest(req: http.IncomingMessage, res: http.ServerResponse, configuredToken: string): boolean {
  const token = configuredToken.trim();
  if (!token) {
    if (isLoopbackAddress(req.socket?.remoteAddress)) return true;
    sendJson(res, 401, { error: 'unauthorized' });
    return false;
  }
  if (!hasValidBearerToken(req, token)) {
    sendJson(res, 401, { error: 'unauthorized' });
    return false;
  }
  return true;
}

function readBodyBuf(req: http.IncomingMessage, maxBytes: number): Promise<Buffer> {
  return new Promise((resP, rejP) => {
    const chunks: Buffer[] = [];
    let total = 0, done = false;
    req.on('data', (c: Buffer) => {
      if (done) return;
      if ((total += c.length) > maxBytes) { done = true; req.destroy(); rejP(new HttpError(413, `body exceeds ${maxBytes} bytes`)); return; }
      chunks.push(c);
    });
    req.on('end', () => { if (!done) { done = true; resP(Buffer.concat(chunks)); } });
    req.on('error', (e) => { if (!done) { done = true; rejP(e); } });
  });
}

async function readJsonObject(req: http.IncomingMessage): Promise<Record<string, unknown>> {
  let parsed: unknown;
  try { parsed = JSON.parse((await readBodyBuf(req, JSON_MAX)).toString('utf8')); }
  catch (err) { if (err instanceof HttpError) throw err; throw new HttpError(400, 'invalid JSON body'); }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new HttpError(400, 'JSON body must be an object');
  return parsed as Record<string, unknown>;
}

async function readMultipart(req: http.IncomingMessage, maxBytes: number): Promise<FormData> {
  const ct = req.headers['content-type'] ?? '';
  if (!ct.toLowerCase().includes('multipart/form-data')) throw new HttpError(400, 'content-type must be multipart/form-data');
  const body = await readBodyBuf(req, maxBytes);
  try { return await new Request('http://localhost/upload', { method: 'POST', headers: { 'content-type': ct }, body: new Uint8Array(body) }).formData(); }
  catch { throw new HttpError(400, 'invalid multipart/form-data body'); }
}

const pathExists = (p: string) => { try { lstatSync(p); return true; } catch { return false; } };
const isInside = (root: string, candidate: string) => candidate === root || candidate.startsWith(root.endsWith(sep) ? root : root + sep);

function resolveRealAncestor(baseDir: string, target?: string): string | null {
  const lex = target !== undefined ? resolve(baseDir, target) : resolve(baseDir);
  let cur = lex;
  const tail: string[] = [];
  while (!pathExists(cur)) {
    const parent = dirname(cur);
    if (parent === cur) return lex;
    tail.unshift(basename(cur));
    cur = parent;
  }
  try { const realCur = realpathSync(cur); return tail.length > 0 ? join(realCur, ...tail) : realCur; } catch { return null; }
}

function normalizeRel(raw: string): string {
  if (raw.includes('\0')) throw new HttpError(400, 'invalid path');
  const slash = raw.trim().replace(/\\/g, '/');
  if (slash === '' || slash === '/' || slash === '.') return '';
  if (slash.startsWith('/') || /^[a-zA-Z]:/.test(slash)) throw new HttpError(400, `path escapes root: ${raw}`);
  return slash;
}

export interface ConfinedLoc { root: string; abs: string; rel: string; realRoot: string; realAbs: string }

export function resolveConfined(rootDir: string, rawRel: string): ConfinedLoc {
  const root = resolve(rootDir), norm = normalizeRel(rawRel), abs = norm ? resolve(root, norm) : root;
  if (!isInside(root, abs)) throw new HttpError(400, `path escapes root: ${rawRel}`);
  const realRoot = resolveRealAncestor(root), realAbs = norm ? resolveRealAncestor(root, norm) : realRoot;
  if (!realRoot || !realAbs || !isInside(realRoot, realAbs)) throw new HttpError(400, `path escapes root via symlink: ${rawRel}`);
  const cleanRel = abs === root ? '' : posix.normalize(abs.slice(root.length + 1).split(sep).join('/'));
  return { root, abs, rel: cleanRel === '.' ? '' : cleanRel, realRoot, realAbs };
}

function assertWritable(rootReal: string, targetAbs: string): void {
  if (!pathExists(targetAbs)) return;
  const lst = lstatSync(targetAbs);
  if (lst.isDirectory()) throw new HttpError(400, 'target is a directory');
  if (lst.isSymbolicLink()) {
    let realTarget: string;
    try { realTarget = realpathSync(targetAbs); } catch { throw new HttpError(400, 'target is a dangling symlink'); }
    if (!isInside(rootReal, realTarget)) throw new HttpError(400, 'target symlink escapes root');
    if (lstatSync(realTarget).isDirectory()) throw new HttpError(400, 'target is a directory');
  }
}

async function writeConfined(rootDir: string, relPath: string, data: string | Buffer, createParents = false): Promise<string> {
  const loc = resolveConfined(rootDir, relPath);
  if (!loc.rel) throw new HttpError(400, 'path must reference a file');
  if (createParents) await mkdir(dirname(loc.abs), { recursive: true });
  const checked = resolveConfined(rootDir, relPath);
  if (!existsSync(dirname(checked.realAbs)) || !(await stat(dirname(checked.realAbs))).isDirectory()) {
    throw new HttpError(400, `parent directory does not exist: ${posix.dirname(checked.rel)}`);
  }
  assertWritable(checked.realRoot, checked.abs);
  await writeFile(checked.realAbs, data);
  return checked.rel;
}

async function requireRegularFile(rootDir: string, relPath: string, missingMsg: string) {
  const loc = resolveConfined(rootDir, relPath);
  if (!loc.rel) throw new HttpError(400, 'path is required');
  if (!existsSync(loc.realAbs)) throw new HttpError(404, missingMsg);
  const st = await stat(loc.realAbs);
  if (st.isDirectory()) throw new HttpError(400, `path is a directory: ${loc.rel}`);
  return { loc, st };
}

const sanitizeAttachment = (name: string) => name.replace(/["\\\x00-\x1f\x7f]/g, '_') || 'download';
const guessMime = (f: string) => MIME_BY_EXT[extname(f).toLowerCase()] ?? 'application/octet-stream';

function asciiFallbackAttachment(name: string): string {
  const cleaned = sanitizeAttachment(name);
  const ascii = cleaned.replace(/[^\x20-\x7e]|["\\;]/g, '_');
  return /^[._]+$/.test(ascii) || !ascii ? 'download' : ascii;
}

function encodeRfc5987ValueChars(name: string): string {
  return encodeURIComponent(name).replace(/['()*]/g, (c) => `%${c.charCodeAt(0).toString(16).toUpperCase()}`);
}

export function formatContentDisposition(filename: string): string {
  const clean = sanitizeAttachment(filename);
  const fallback = asciiFallbackAttachment(clean);
  return `attachment; filename="${fallback}"; filename*=UTF-8''${encodeRfc5987ValueChars(clean)}`;
}

function isStreamAbortError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false;
  const code = (err as { code?: unknown }).code;
  return code === 'ERR_STREAM_PREMATURE_CLOSE' || code === 'ECONNRESET' || code === 'EPIPE' || code === 'ABORT_ERR';
}

function ustarHdr(name: string, mode: number, size: number, mtimeSec: number, tf: string): Buffer {
  const h = Buffer.alloc(512);
  Buffer.from(name, 'utf8').subarray(0, 100).copy(h, 0);
  h.write(`${(mode & 0o7777).toString(8).padStart(6, '0')} \x00000000 \x00000000 \x00`, 100, 'ascii');
  h.write(`${size.toString(8).padStart(11, '0')}\x00${Math.max(0, Math.floor(mtimeSec)).toString(8).padStart(11, '0')}\x00`, 124, 'ascii');
  h.fill(0x20, 148, 156).write(tf, 156, 1, 'ascii');
  h.write('ustar\x0000', 257, 8, 'ascii');
  let sum = 0;
  for (let i = 0; i < 512; i++) sum += h[i];
  h.write(`${sum.toString(8).padStart(6, '0')}\x00 `, 148, 'ascii');
  return h;
}

function tarHeaders(tarPath: string, mode: number, size: number, mtimeSec: number, isDir: boolean): Buffer {
  const tf = isDir ? '5' : '0';
  if (Buffer.byteLength(tarPath, 'utf8') <= 100 && !/[^\x20-\x7e]/.test(tarPath)) return ustarHdr(tarPath, mode, size, mtimeSec, tf);
  const body = ` path=${tarPath}\n`, bodyBytes = Buffer.byteLength(body, 'utf8');
  let len = bodyBytes + 1;
  while (String(len).length + bodyBytes !== len) len = String(len).length + bodyBytes;
  const pax = Buffer.from(`${len}${body}`, 'utf8');
  const paxHdr = ustarHdr(`PaxHeaders/${basename(tarPath)}`.slice(0, 99), 0o644, pax.length, mtimeSec, 'x');
  return Buffer.concat([paxHdr, pax, Buffer.alloc((512 - (pax.length % 512)) % 512), ustarHdr(tarPath.slice(0, 99), mode, size, mtimeSec, tf)]);
}

async function streamTarGz(targetReal: string, rootName: string, res: http.ServerResponse): Promise<void> {
  const pass = new PassThrough();
  const gzip = createGzip();
  const ac = new AbortController();
  const { signal } = ac;
  let pipeError: unknown = null;

  const abort = () => {
    if (!signal.aborted) ac.abort();
  };
  const onResClose = () => {
    if (!res.writableEnded) abort();
  };
  res.once('close', onResClose);
  res.once('error', abort);
  pass.once('close', abort);
  pass.once('error', abort);

  const pipeDone = pipeline(pass, gzip, res).catch((err) => {
    pipeError = err;
    abort();
  });

  const walk = async (absPath: string, tarRel: string): Promise<void> => {
    if (signal.aborted) return;
    const lst = lstatSync(absPath);
    if (lst.isSymbolicLink()) return;
    if (lst.isDirectory()) {
      pass.write(tarHeaders(tarRel.endsWith('/') ? tarRel : `${tarRel}/`, lst.mode || 0o755, 0, lst.mtimeMs / 1000, true));
      for (const c of (await readdir(absPath, { withFileTypes: true })).sort((a, b) => a.name.localeCompare(b.name))) {
        if (signal.aborted) return;
        if (c.name !== SHELL_HISTORY_FILE && !c.isSymbolicLink()) await walk(join(absPath, c.name), `${tarRel}/${c.name}`);
      }
      return;
    }
    if (!lst.isFile()) return;
    pass.write(tarHeaders(tarRel, lst.mode || 0o644, lst.size, lst.mtimeMs / 1000, false));
    if (lst.size > 0) {
      await new Promise<void>((resR, rejR) => {
        if (signal.aborted) {
          resR();
          return;
        }
        const rs = createReadStream(absPath);
        let settled = false;
        const finish = (err?: unknown) => {
          if (settled) return;
          settled = true;
          signal.removeEventListener('abort', onAbort);
          pass.off('drain', onDrain);
          rs.off('data', onData);
          rs.off('end', onEnd);
          rs.off('error', onErr);
          if (!rs.destroyed) rs.destroy();
          if (err) rejR(err);
          else resR();
        };
        const onDrain = () => {
          if (!signal.aborted && !rs.destroyed) rs.resume();
        };
        const onData = (c: Buffer | string) => {
          if (signal.aborted) {
            finish();
            return;
          }
          if (!pass.write(c)) {
            rs.pause();
            pass.once('drain', onDrain);
          }
        };
        const onEnd = () => finish();
        const onErr = (err: Error) => finish(err);
        const onAbort = () => finish();
        signal.addEventListener('abort', onAbort, { once: true });
        rs.on('data', onData);
        rs.on('end', onEnd);
        rs.on('error', onErr);
      });
      if (signal.aborted) return;
      const pad = (512 - (lst.size % 512)) % 512;
      if (pad > 0) pass.write(Buffer.alloc(pad));
    }
  };

  try {
    await walk(targetReal, rootName);
    if (!signal.aborted) {
      pass.write(Buffer.alloc(1024));
      pass.end();
    } else if (!pass.destroyed) {
      pass.destroy();
    }
    await pipeDone;
    if (pipeError && !isStreamAbortError(pipeError) && !signal.aborted) {
      throw pipeError;
    }
  } catch (err) {
    abort();
    if (!pass.destroyed) pass.destroy(err instanceof Error ? err : new Error(String(err)));
    await pipeDone;
    if (!isStreamAbortError(err)) throw err;
  } finally {
    res.off('close', onResClose);
    res.off('error', abort);
    pass.off('close', abort);
    pass.off('error', abort);
    if (!gzip.destroyed) gzip.destroy();
  }
}

interface ArchiveEntry { name: string; data: Buffer }

function parseZip(buf: Buffer): ArchiveEntry[] {
  let eocd = -1;
  for (let i = buf.length - 22; i >= Math.max(0, buf.length - 22 - 65535); i--) {
    if (buf.readUInt32LE(i) === 0x06054b50 && i + 22 + buf.readUInt16LE(i + 20) === buf.length) { eocd = i; break; }
  }
  if (eocd < 0) throw new HttpError(400, 'invalid zip archive');
  const [total, cdSize, cdOff] = [buf.readUInt16LE(eocd + 10), buf.readUInt32LE(eocd + 12), buf.readUInt32LE(eocd + 16)];
  if (total === 0xffff || cdOff === 0xffffffff || cdOff + cdSize > eocd) throw new HttpError(400, 'corrupt zip directory');
  if (total > ARCHIVE_MAX_FILES) throw new HttpError(400, 'archive contains too many entries');
  const out: ArchiveEntry[] = [];
  for (let i = 0, pos = cdOff, totalUncomp = 0; i < total; i++) {
    if (pos + 46 > eocd || buf.readUInt32LE(pos) !== 0x02014b50) throw new HttpError(400, 'corrupt zip central directory');
    const [flags, method, crc, compSz, uncompSz, nLen, xLen, cLen] = [
      buf.readUInt16LE(pos + 8), buf.readUInt16LE(pos + 10), buf.readUInt32LE(pos + 16), buf.readUInt32LE(pos + 20),
      buf.readUInt32LE(pos + 24), buf.readUInt16LE(pos + 28), buf.readUInt16LE(pos + 30), buf.readUInt16LE(pos + 32),
    ];
    const [extAttr, lOff] = [buf.readUInt32LE(pos + 38), buf.readUInt32LE(pos + 42)];
    if (pos + 46 + nLen + xLen + cLen > eocd) throw new HttpError(400, 'truncated zip header');
    const name = buf.subarray(pos + 46, pos + 46 + nLen).toString('utf8');
    pos += 46 + nLen + xLen + cLen;
    if ((flags & 1) !== 0) throw new HttpError(400, 'encrypted zip entries are not supported');
    if (name.endsWith('/') || ((extAttr >>> 16) & 0o170000) === 0o120000) continue;
    if (uncompSz > ARCHIVE_MAX_FILE || lOff + 30 > cdOff || buf.readUInt32LE(lOff) !== 0x04034b50) throw new HttpError(400, `invalid zip entry: ${name}`);
    const dStart = lOff + 30 + buf.readUInt16LE(lOff + 26) + buf.readUInt16LE(lOff + 28);
    if (dStart + compSz > cdOff) throw new HttpError(400, `zip entry out of bounds: ${name}`);
    const comp = buf.subarray(dStart, dStart + compSz);
    let data: Buffer;
    if (method === 0) data = Buffer.from(comp);
    else if (method === 8) {
      try { data = inflateRawSync(comp, { maxOutputLength: ARCHIVE_MAX_FILE }); } catch { throw new HttpError(400, `failed to inflate: ${name}`); }
    } else throw new HttpError(400, `unsupported zip compression method (${method})`);
    if (crc32(data) !== crc) throw new HttpError(400, `zip CRC mismatch: ${name}`);
    if ((totalUncomp += data.length) > ARCHIVE_MAX_TOTAL) throw new HttpError(400, 'extracted archive exceeds size limit');
    out.push({ name, data });
  }
  return out;
}

function parseTarGz(gzBuf: Buffer): ArchiveEntry[] {
  let tarBuf: Buffer;
  try { tarBuf = gunzipSync(gzBuf, { maxOutputLength: ARCHIVE_MAX_TOTAL }); } catch { throw new HttpError(400, 'invalid tar.gz archive'); }
  const out: ArchiveEntry[] = [];
  for (let offset = 0, totalUncomp = 0, paxPath: string | null = null, gnuLong: string | null = null; offset + 512 <= tarBuf.length;) {
    const hdr = tarBuf.subarray(offset, offset + 512);
    if (hdr.every((b) => b === 0)) break;
    const str = (a: number, b: number) => { const s = hdr.subarray(a, b); const n = s.indexOf(0); return (n >= 0 ? s.subarray(0, n) : s).toString('utf8'); };
    const size = str(124, 136).trim() ? Number.parseInt(str(124, 136).trim(), 8) : 0;
    if (!Number.isFinite(size) || size < 0 || size > ARCHIVE_MAX_FILE) throw new HttpError(400, 'invalid tar entry size');
    const tc = String.fromCharCode(hdr[156] || 0x30), dataEnd = offset + 512 + size;
    if (dataEnd > tarBuf.length) throw new HttpError(400, 'truncated tar entry');
    const data = tarBuf.subarray(offset + 512, dataEnd);
    offset = offset + 512 + Math.ceil(size / 512) * 512;
    if (tc === 'x') {
      for (const line of data.toString('utf8').split('\n')) {
        const sp = line.indexOf(' '), eq = sp >= 0 ? line.indexOf('=', sp + 1) : -1;
        if (eq > 0 && line.slice(sp + 1, eq) === 'path') paxPath = line.slice(eq + 1);
      }
      continue;
    }
    if (tc === 'L') { gnuLong = data.toString('utf8').replace(/\0+$/, ''); continue; }
    const name = paxPath ?? gnuLong ?? (str(345, 500) ? `${str(345, 500)}/${str(0, 100)}` : str(0, 100));
    paxPath = gnuLong = null;
    if (tc !== '0' && tc !== '\0') continue;
    if ((totalUncomp += data.length) > ARCHIVE_MAX_TOTAL || out.length >= ARCHIVE_MAX_FILES) throw new HttpError(400, 'archive exceeds limits');
    out.push({ name, data: Buffer.from(data) });
  }
  return out;
}

function sanitizeArchiveEntries(entries: ArchiveEntry[], stripCommonTopDir = true): ArchiveEntry[] {
  const cleaned: ArchiveEntry[] = [];
  for (const e of entries) {
    if (e.name.includes('\0')) throw new HttpError(400, 'archive entry contains NUL byte');
    let p = e.name.replace(/\\/g, '/');
    while (p.startsWith('./')) p = p.slice(2);
    if (!p || p.startsWith('__MACOSX/') || p === '.DS_Store' || p.endsWith('/.DS_Store')) continue;
    if (p.startsWith('/') || /^[a-zA-Z]:/.test(p)) throw new HttpError(400, `unsafe absolute archive entry: ${e.name}`);
    const segs = p.split('/').filter(Boolean);
    if (segs.some((s) => s === '..' || s === '.')) throw new HttpError(400, `unsafe archive path traversal: ${e.name}`);
    cleaned.push({ name: segs.join('/'), data: e.data });
  }
  if (stripCommonTopDir && cleaned.length > 0 && cleaned[0].name.indexOf('/') > 0) {
    const prefix = cleaned[0].name.slice(0, cleaned[0].name.indexOf('/') + 1);
    if (cleaned.every((item) => item.name.startsWith(prefix))) {
      return cleaned.map((item) => ({ name: item.name.slice(prefix.length), data: item.data })).filter((x) => x.name.length > 0);
    }
  }
  return cleaned;
}

function validateMemoryName(raw: string): string {
  const name = safeDecode(raw).trim();
  if (!name || name.includes('/') || name.includes('\\') || name.includes('\0') || name.startsWith('.') || !name.endsWith('.md')) {
    throw new HttpError(400, `invalid memory file name: ${raw}`);
  }
  return name;
}

function validateSkillName(raw: string): string {
  const name = safeDecode(raw).trim();
  if (!name || !SKILL_NAME_RE.test(name) || name.includes('..')) throw new HttpError(400, `invalid skill name: ${raw}`);
  return name;
}

function parseSkillDescription(md: string): string {
  if (!md.startsWith('---')) return '';
  const end = md.indexOf('\n---', 3);
  if (end < 0) return '';
  for (const line of md.slice(3, end).split(/\r?\n/)) {
    const m = /^description:\s*(.+)$/.exec(line.trim());
    if (m) return m[1].trim().replace(/^['"]|['"]$/g, '');
  }
  return '';
}

async function listSkillDirFiles(skillDirReal: string): Promise<Array<{ path: string; size: number }>> {
  const files: Array<{ path: string; size: number }> = [];
  const walk = async (dir: string, relPrefix: string): Promise<void> => {
    for (const d of await readdir(dir, { withFileTypes: true })) {
      if (d.isSymbolicLink() || d.name === '.DS_Store') continue;
      const abs = join(dir, d.name), rel = relPrefix ? `${relPrefix}/${d.name}` : d.name;
      if (d.isDirectory()) await walk(abs, rel);
      else if (d.isFile()) files.push({ path: rel, size: (await stat(abs)).size });
    }
  };
  await walk(skillDirReal, '');
  return files.sort((a, b) => a.path.localeCompare(b.path));
}



async function readPreviewFile(absPath: string, rel: string, size: number) {
  const fh = await open(absPath, 'r');
  try {
    const rawBuf = Buffer.allocUnsafe(PREVIEW_MAX + 1);
    const { bytesRead } = await fh.read(rawBuf, 0, PREVIEW_MAX + 1, 0);
    const truncated = bytesRead > PREVIEW_MAX;
    const slice = rawBuf.subarray(0, truncated ? PREVIEW_MAX : bytesRead);
    let content = '', binary = slice.includes(0);
    if (!binary) {
      let decoded: string | null = null;
      for (let trim = 0; trim <= (truncated ? Math.min(3, slice.length) : 0); trim++) {
        try { decoded = utf8Fatal.decode(slice.subarray(0, slice.length - trim)); break; } catch { /* split UTF-8 */ }
      }
      if (decoded === null) binary = true; else content = decoded;
    }
    return { path: rel, name: basename(absPath), content, size, truncated, binary };
  } finally { await fh.close(); }
}

export function createFilesApiHandler(opts: FilesApiOptions) {
  const workspaceBase = resolve(opts.workspaceBase), claudeDir = resolve(opts.claudeConfigDir), skillsBase = join(claudeDir, 'skills');
  const ok = (res: http.ServerResponse, payload: unknown) => { sendJson(res, 200, payload); return true; };

  function resolveWsRoot(wid: string, userId: string | undefined): string {
    if (!WID_RE.test(wid) || wid === 'users') throw new HttpError(400, `invalid workspace id: ${wid}`);
    if (userId?.includes('\0')) throw new HttpError(400, 'invalid user_id');
    const safeId = sanitizeUserId(userId);
    const legacyLoc = resolveConfined(workspaceBase, wid);
    if (!safeId) return legacyLoc.abs;
    const userLoc = resolveConfined(workspaceBase, `users/${safeId}/${wid}`);
    if (pathExists(userLoc.abs)) return userLoc.abs;
    if (pathExists(legacyLoc.abs)) return legacyLoc.abs;
    return userLoc.abs;
  }

  function resolveSkillFileRel(sRoot: string, skillName: string, rawRel: string): string {
    const skillLoc = resolveConfined(sRoot, skillName);
    const relLoc = resolveConfined(skillLoc.abs, rawRel);
    if (!relLoc.rel) throw new HttpError(400, 'file path is required');
    return `${skillName}/${relLoc.rel}`;
  }

  async function listWsEntries(loc: ConfinedLoc) {
    if (!pathExists(loc.realAbs)) return [];
    if (!(await stat(loc.realAbs)).isDirectory()) throw new HttpError(400, 'path is not a directory');
    const entries: Array<{ name: string; path: string; is_dir: boolean; size: number; mod_time: string }> = [];
    for (const d of await readdir(loc.realAbs, { withFileTypes: true })) {
      if (d.name === SHELL_HISTORY_FILE) continue;
      try {
        const lst = lstatSync(join(loc.realAbs, d.name));
        const rc = lst.isSymbolicLink() ? resolveRealAncestor(join(loc.realAbs, d.name)) : null;
        const ts = rc && isInside(loc.realRoot, rc) && existsSync(rc) ? await stat(rc) : null;
        const info = ts ?? lst;
        entries.push({ name: d.name, path: loc.rel ? `${loc.rel}/${d.name}` : d.name, is_dir: ts ? ts.isDirectory() : (!lst.isSymbolicLink() && lst.isDirectory()), size: info.size, mod_time: info.mtime.toISOString() });
      } catch { continue; }
    }
    return entries.sort((a, b) => (a.is_dir !== b.is_dir ? (a.is_dir ? -1 : 1) : a.name.localeCompare(b.name)));
  }

  async function handleWorkspace(method: string, subPath: string, url: URL, req: http.IncomingMessage, res: http.ServerResponse): Promise<boolean> {
    const parts = subPath.split('/'), wid = safeDecode(parts[0] ?? ''), action = parts.slice(1).join('/');
    if (!wid) throw new HttpError(400, 'workspace id is required');
    const userId = extractRequestUserId(req, url);
    if (method === 'DELETE' && action === '') {
      if (!WID_RE.test(wid) || wid === 'users') throw new HttpError(400, `invalid workspace id: ${wid}`);
      if (userId?.includes('\0')) throw new HttpError(400, 'invalid user_id');
      const safeId = sanitizeUserId(userId);
      const legacyLoc = resolveConfined(workspaceBase, wid);
      if (safeId) {
        const userLoc = resolveConfined(workspaceBase, `users/${safeId}/${wid}`);
        if (pathExists(userLoc.abs)) await rm(userLoc.abs, { recursive: true, force: true });
      }
      if (pathExists(legacyLoc.abs)) await rm(legacyLoc.abs, { recursive: true, force: true });
      return ok(res, { ok: true });
    }
    if (method === 'GET' && action === 'list') {
      const wsRoot = resolveWsRoot(wid, userId);
      const loc = resolveConfined(wsRoot, url.searchParams.get('path') ?? '');
      return ok(res, { path: loc.rel, entries: await listWsEntries(loc) });
    }
    if (method === 'GET' && action === 'read') {
      const wsRoot = resolveWsRoot(wid, userId);
      const { loc, st } = await requireRegularFile(wsRoot, url.searchParams.get('path') ?? '', 'file not found');
      return ok(res, await readPreviewFile(loc.realAbs, loc.rel, st.size));
    }
    if (method === 'PUT' && action === 'write') {
      const wsRoot = resolveWsRoot(wid, userId);
      const body = await readJsonObject(req), relPath = mustString(body.path, 'path'), content = mustString(body.content, 'content');
      if (Buffer.byteLength(content, 'utf8') > PREVIEW_MAX) throw new HttpError(400, 'content exceeds 1 MiB limit');
      const loc = resolveConfined(wsRoot, relPath);
      if (dirname(loc.abs) === loc.root && !existsSync(loc.root)) await mkdir(loc.root, { recursive: true });
      return ok(res, { ok: true, path: await writeConfined(wsRoot, relPath, content, false) });
    }
    if (method === 'POST' && action === 'upload') {
      const wsRoot = resolveWsRoot(wid, userId);
      const form = await readMultipart(req, UPLOAD_MAX), fileVal = form.get('file');
      if (!(fileVal instanceof File)) throw new HttpError(400, 'multipart file field is required');
      const rawDir = typeof form.get('path') === 'string' ? (form.get('path') as string) : '', fname = posix.basename((fileVal.name || '').replace(/\\/g, '/'));
      if (!fname || fname === '.' || fname === '..' || fname.includes('/') || fname.includes('\0')) throw new HttpError(400, `invalid filename: ${fileVal.name}`);
      const dirLoc = resolveConfined(wsRoot, rawDir);
      if (!dirLoc.rel && !existsSync(dirLoc.root)) await mkdir(dirLoc.root, { recursive: true });
      const checkedDir = resolveConfined(wsRoot, rawDir);
      if (!existsSync(checkedDir.realAbs) || !(await stat(checkedDir.realAbs)).isDirectory()) throw new HttpError(400, `target directory does not exist: ${rawDir}`);
      const relTarget = checkedDir.rel ? `${checkedDir.rel}/${fname}` : fname;
      await writeConfined(wsRoot, relTarget, Buffer.from(await fileVal.arrayBuffer()), false);
      return ok(res, { ok: true, path: relTarget });
    }
    if (method === 'GET' && (action === 'download' || action === 'archive')) {
      const wsRoot = resolveWsRoot(wid, userId);
      const loc = resolveConfined(wsRoot, url.searchParams.get('path') ?? '');
      if (!existsSync(loc.realAbs)) throw new HttpError(404, `path not found: ${loc.rel || wid}`);
      const st = await stat(loc.realAbs), baseName = sanitizeAttachment(basename(loc.realAbs) || wid);
      if (action === 'download' && !st.isDirectory()) {
        res.writeHead(200, {
          'content-type': guessMime(baseName),
          'content-length': String(st.size),
          'content-disposition': formatContentDisposition(baseName),
        });
        await pipeline(createReadStream(loc.realAbs), res).catch((err) => {
          if (!isStreamAbortError(err)) throw err;
        });
        return true;
      }
      res.writeHead(200, {
        'content-type': 'application/gzip',
        'content-disposition': formatContentDisposition(`${baseName}.tar.gz`),
      });
      await streamTarGz(loc.realAbs, baseName, res);
      return true;
    }
    if (method === 'GET' && action === 'raw') {
      const wsRoot = resolveWsRoot(wid, userId);
      const { loc, st } = await requireRegularFile(wsRoot, url.searchParams.get('path') ?? '', 'file not found');
      res.writeHead(200, { 'content-type': guessMime(basename(loc.realAbs)), 'content-length': String(st.size), 'content-security-policy': 'sandbox allow-scripts allow-forms allow-popups allow-modals', 'x-content-type-options': 'nosniff', 'cache-control': 'no-store' });
      await pipeline(createReadStream(loc.realAbs), res).catch((err) => {
        if (!isStreamAbortError(err)) throw err;
      });
      return true;
    }
    if (method === 'POST' && action === 'mkdir') {
      const wsRoot = resolveWsRoot(wid, userId);
      const body = await readJsonObject(req), loc = resolveConfined(wsRoot, typeof body.path === 'string' ? body.path : '');
      if (pathExists(loc.realAbs) && !(await stat(loc.realAbs)).isDirectory()) throw new HttpError(400, 'target exists and is not a directory');
      await mkdir(loc.realAbs, { recursive: true });
      return ok(res, { ok: true, path: loc.rel });
    }
    if (method === 'POST' && action === 'rename') {
      const wsRoot = resolveWsRoot(wid, userId);
      const body = await readJsonObject(req), oldLoc = resolveConfined(wsRoot, mustString(body.old_path, 'old_path')), newLoc = resolveConfined(wsRoot, mustString(body.new_path, 'new_path'));
      if (!oldLoc.rel || !newLoc.rel) throw new HttpError(400, 'cannot rename workspace root');
      if (!existsSync(oldLoc.realAbs)) throw new HttpError(404, `source not found: ${oldLoc.rel}`);
      const newParent = resolveConfined(wsRoot, posix.dirname(newLoc.rel) === '.' ? '' : posix.dirname(newLoc.rel));
      if (!existsSync(newParent.realAbs) || !(await stat(newParent.realAbs)).isDirectory()) throw new HttpError(400, 'destination parent missing');
      const destAbs = join(newParent.realAbs, basename(newLoc.abs));
      if (pathExists(destAbs)) throw new HttpError(400, `destination already exists: ${newLoc.rel}`);
      await rename(oldLoc.realAbs, destAbs);
      return ok(res, { ok: true, old_path: oldLoc.rel, new_path: newLoc.rel });
    }
    if (method === 'DELETE' && action === 'item') {
      const wsRoot = resolveWsRoot(wid, userId);
      const norm = normalizeRel(url.searchParams.get('path') ?? '');
      const abs = norm ? resolve(wsRoot, norm) : wsRoot;
      if (!norm || abs === wsRoot || !isInside(wsRoot, abs)) throw new HttpError(400, 'cannot delete workspace root or out-of-bounds path');
      const rel = posix.normalize(abs.slice(wsRoot.length + 1).split(sep).join('/'));
      const parentLoc = resolveConfined(wsRoot, posix.dirname(rel) === '.' ? '' : posix.dirname(rel));
      if (existsSync(parentLoc.realAbs)) await rm(join(parentLoc.realAbs, basename(abs)), { recursive: true, force: true });
      return ok(res, { ok: true });
    }
    return false;
  }

  async function handleMemory(method: string, subPath: string, req: http.IncomingMessage, res: http.ServerResponse): Promise<boolean> {
    const memoryDir = join(claudeDir, 'memory'), settingsPath = join(claudeDir, 'settings.json');
    const readClaudeMd = async () => {
      const policy = await platformPolicy(claudeDir);
      return { content: policy.content, exists: policy.revision > 1 };
    };
    const listMemFiles = async () => {
      if (!existsSync(memoryDir)) return [];
      const dirLoc = resolveConfined(claudeDir, 'memory');
      const out: Array<{ name: string; size: number; mod_time: string; index: boolean }> = [];
      for (const d of await readdir(dirLoc.realAbs, { withFileTypes: true })) {
        if (!d.name.endsWith('.md') || d.name.startsWith('.') || d.isSymbolicLink() || d.isDirectory()) continue;
        try {
          const st = await stat(join(dirLoc.realAbs, d.name));
          if (st.isFile()) out.push({ name: d.name, size: st.size, mod_time: st.mtime.toISOString(), index: d.name === 'MEMORY.md' });
        } catch { continue; }
      }
      return out.sort((a, b) => (a.index !== b.index ? (a.index ? -1 : 1) : a.name.localeCompare(b.name)));
    };

    if (method === 'GET' && subPath === 'summary') {
      let settings_toggles: SettingsTogglesResult | null = null;
      let settings_toggles_error: string | undefined;
      const [md, files] = await Promise.all([
        readClaudeMd(),
        listMemFiles(),
        readSettingsToggles(settingsPath)
          .then((res) => { settings_toggles = res; })
          .catch((err) => {
            settings_toggles_error = err instanceof Error ? err.message : String(err);
          }),
      ]);
      return ok(res, {
        claude_md: md.content,
        claude_md_exists: md.exists,
        claude_md_path: join(claudeDir, 'CLAUDE.md'),
        memory_dir: memoryDir,
        settings_toggles,
        ...(settings_toggles_error ? { settings_toggles_error } : {}),
        files,
      });
    }
    if (method === 'GET' && subPath === 'claude-md') return ok(res, await readClaudeMd());
    if (method === 'GET' && subPath === 'platform-policy') return ok(res, await platformPolicy(claudeDir));
    if (method === 'PUT' && (subPath === 'platform-policy' || subPath === 'claude-md')) {
      const body = await readJsonObject(req);
      // Older callers may only initialize a missing file, never overwrite a reviewed policy.
      if (subPath === 'claude-md' && body.expected_revision === undefined) body.expected_revision = 1;
      return ok(res, await platformPolicy(claudeDir, body));
    }
    if (method === 'GET' && subPath === 'settings-toggles') return ok(res, await readSettingsToggles(settingsPath));
    if (method === 'PUT' && subPath === 'settings-toggles') {
      const body = await readJsonObject(req);
      const pick = (k: string) => {
        if (body[k] === undefined || body[k] === null) return undefined;
        if (typeof body[k] !== 'boolean') throw new HttpError(400, `${k} must be boolean`);
        return body[k] as boolean;
      };
      let settingsVersion: number | undefined;
      if (body.settings_version !== undefined && body.settings_version !== null) {
        if (typeof body.settings_version !== 'number' || !Number.isFinite(body.settings_version) || body.settings_version < 0) {
          throw new HttpError(400, 'settings_version must be a non-negative finite number');
        }
        settingsVersion = body.settings_version;
      }
      return ok(res, await writeSettingsToggles(claudeDir, pick('auto_memory_enabled'), pick('auto_dream_enabled'), settingsVersion));
    }
    if (subPath.startsWith('files/')) {
      const name = validateMemoryName(subPath.slice('files/'.length));
      if (method === 'GET') {
        if (!existsSync(memoryDir)) throw new HttpError(404, `memory file not found: ${name}`);
        const { loc } = await requireRegularFile(claudeDir, `memory/${name}`, `memory file not found: ${name}`);
        return ok(res, { name, content: await readFile(loc.realAbs, 'utf8') });
      }
      if (method === 'PUT') { await writeConfined(claudeDir, `memory/${name}`, mustString((await readJsonObject(req)).content, 'content'), true); return ok(res, { ok: true, name }); }
      if (method === 'DELETE') {
        if (!existsSync(memoryDir)) throw new HttpError(404, `memory file not found: ${name}`);
        const loc = resolveConfined(claudeDir, `memory/${name}`);
        if (!pathExists(loc.abs)) throw new HttpError(404, `memory file not found: ${name}`);
        await rm(loc.abs, { force: true });
        return ok(res, { ok: true });
      }
    }
    return false;
  }

  async function handleSkills(method: string, subPath: string, url: URL, req: http.IncomingMessage, res: http.ServerResponse): Promise<boolean> {
    const confineSkillsRoot = () => resolveConfined(claudeDir, 'skills').realAbs;
    if (method === 'POST' && subPath === 'sync-builtin') {
      const body = await readJsonObject(req);
      if (!body.files || typeof body.files !== 'object' || Array.isArray(body.files)) throw new HttpError(400, 'files map is required');
      const sRoot = confineSkillsRoot();
      const writes = Object.entries(body.files as Record<string, unknown>).map(([rawKey, val]) => {
        const content = mustString(val, `files[${rawKey}]`), normKey = normalizeRel(rawKey), idx = normKey.indexOf('/');
        if (idx <= 0 || idx === normKey.length - 1) throw new HttpError(400, `sync key must be <skill>/<path>: ${rawKey}`);
        return { combined: resolveSkillFileRel(sRoot, validateSkillName(normKey.slice(0, idx)), normKey.slice(idx + 1)), content };
      });
      const obsolete: string[] = [];
      if (body.remove_obsolete !== undefined) {
        if (!Array.isArray(body.remove_obsolete)) throw new HttpError(400, 'remove_obsolete must be string[]');
        for (const item of body.remove_obsolete) obsolete.push(validateSkillName(mustString(item, 'remove_obsolete item')));
      }
      await mkdir(sRoot, { recursive: true });
      for (const w of writes) await writeConfined(sRoot, w.combined, w.content, true);
      for (const name of obsolete) {
        const target = resolve(sRoot, name);
        if (isInside(sRoot, target) && pathExists(target)) await rm(target, { recursive: true, force: true });
      }
      return ok(res, { ok: true, synced_files: writes.length, removed: obsolete });
    }
    if (method === 'GET' && subPath === 'list') {
      if (!existsSync(skillsBase)) return ok(res, { skills: [] });
      const baseLoc = resolveConfined(claudeDir, 'skills');
      const skills: Array<{ name: string; description: string; files: Array<{ path: string; size: number }> }> = [];
      for (const d of (await readdir(baseLoc.realAbs, { withFileTypes: true })).sort((a, b) => a.name.localeCompare(b.name))) {
        if (d.name.startsWith('.') || d.isSymbolicLink() || !d.isDirectory() || !SKILL_NAME_RE.test(d.name)) continue;
        const skillDir = join(baseLoc.realAbs, d.name), mdPath = join(skillDir, 'SKILL.md');
        const description = existsSync(mdPath) && !lstatSync(mdPath).isSymbolicLink() ? parseSkillDescription(await readFile(mdPath, 'utf8')) : '';
        skills.push({ name: d.name, description, files: await listSkillDirFiles(skillDir) });
      }
      return ok(res, { skills });
    }
    if (method === 'POST' && subPath === '') {
      const body = await readJsonObject(req), name = validateSkillName(mustString(body.name, 'name'));
      await writeConfined(confineSkillsRoot(), `${name}/SKILL.md`, mustString(body.content, 'content'), true);
      return ok(res, { ok: true, name });
    }
    if (method === 'POST' && subPath === 'upload') {
      const form = await readMultipart(req, ARCHIVE_MAX_FILE), fileVal = form.get('file');
      if (!(fileVal instanceof File)) throw new HttpError(400, 'multipart file field is required');
      const rawName = typeof form.get('name') === 'string' ? (form.get('name') as string).trim() : '';
      const origBase = posix.basename((fileVal.name || '').replace(/\\/g, '/'));
      const name = validateSkillName(rawName || origBase.replace(/\.(tar\.gz|tgz|zip)$/i, '').replace(/\.[^.]+$/, ''));
      const rawBuf = Buffer.from(await fileVal.arrayBuffer()), lower = origBase.toLowerCase();
      const preservePaths = form.get('preserve_paths') === '1';
      let entries: ArchiveEntry[];
      if (lower.endsWith('.zip')) entries = sanitizeArchiveEntries(parseZip(rawBuf), !preservePaths);
      else if (lower.endsWith('.tar.gz') || lower.endsWith('.tgz')) entries = sanitizeArchiveEntries(parseTarGz(rawBuf), !preservePaths);
      else {
        if (!origBase || origBase === '.' || origBase === '..' || origBase.includes('/')) throw new HttpError(400, `invalid filename: ${fileVal.name}`);
        entries = [{ name: origBase, data: rawBuf }];
      }
      const sRoot = confineSkillsRoot();
      const validated = entries.map((e) => ({ combined: resolveSkillFileRel(sRoot, name, e.name), data: e.data }));
      await mkdir(sRoot, { recursive: true });
      for (const item of validated) await writeConfined(sRoot, item.combined, item.data, true);
      return ok(res, { ok: true, name, files: validated.length });
    }
    const parts = subPath.split('/'), name = validateSkillName(parts[0] ?? ''), rest = parts.slice(1).join('/'), sRoot = confineSkillsRoot();
    if (method === 'DELETE' && rest === '') {
      const target = resolve(sRoot, name);
      if (isInside(sRoot, target) && pathExists(target)) await rm(target, { recursive: true, force: true });
      return ok(res, { ok: true });
    }
    if (method === 'GET' && rest === 'files') {
      const loc = resolveConfined(sRoot, name);
      if (!existsSync(loc.realAbs)) throw new HttpError(404, `skill not found: ${name}`);
      if (!(await stat(loc.realAbs)).isDirectory()) throw new HttpError(400, 'skill path is not a directory');
      return ok(res, { files: await listSkillDirFiles(loc.realAbs) });
    }
    if (rest === 'file') {
      if (method === 'GET') {
        const combined = resolveSkillFileRel(sRoot, name, url.searchParams.get('path')?.trim() || 'SKILL.md');
        const { loc } = await requireRegularFile(sRoot, combined, `skill file not found: ${combined}`);
        return ok(res, { path: loc.rel.slice(name.length + 1), content: await readFile(loc.realAbs, 'utf8') });
      }
      if (method === 'PUT') {
        const body = await readJsonObject(req);
        const combined = resolveSkillFileRel(sRoot, name, typeof body.path === 'string' && body.path.trim() ? body.path.trim() : 'SKILL.md');
        const written = await writeConfined(sRoot, combined, mustString(body.content, 'content'), true);
        return ok(res, { ok: true, path: written.slice(name.length + 1) });
      }
    }
    return false;
  }

  return async (req: http.IncomingMessage, res: http.ServerResponse, url: URL): Promise<boolean> => {
    const m = (req.method ?? 'GET').toUpperCase(), p = url.pathname;
    if (!p.startsWith('/internal/')) return false;
    try {
      if (p.startsWith('/internal/workspaces/')) return await handleWorkspace(m, p.slice(21), url, req, res);
      if (p.startsWith('/internal/memory/')) return await handleMemory(m, p.slice(17), req, res);
      if (p === '/internal/skills' || p.startsWith('/internal/skills/')) return await handleSkills(m, p.length === 16 ? '' : p.slice(17), url, req, res);
      return false;
    } catch (err) {
      const status = err instanceof HttpError || err instanceof SettingsHttpError ? err.status : 500;
      sendJson(res, status, { error: err instanceof Error ? err.message : String(err) });
      return true;
    }
  };
}
