import { spawn } from 'node:child_process';
import type http from 'node:http';

export const MAX_PDF_HTML_BYTES = 2 * 1024 * 1024;
export const DEFAULT_PDF_TIMEOUT_MS = 25_000;
export const MAX_PDF_CONCURRENCY = 2;
export const MAX_PDF_QUEUE = 4;

const PDF_MAGIC = Buffer.from('%PDF-', 'ascii');
const JSON_ENVELOPE_OVERHEAD_BYTES = 64 * 1024;
const MAX_STDERR_BYTES = 64 * 1024;
const utf8Fatal = new TextDecoder('utf-8', { fatal: true });

export const WEASYPRINT_PYTHON_SCRIPT = [
  'import sys',
  'import weasyprint',
  '',
  'def blocked_url_fetcher(url, *args, **kwargs):',
  '    raise ValueError(f"Blocked external resource fetch: {url}")',
  '',
  'html_bytes = sys.stdin.buffer.read()',
  'html_text = html_bytes.decode("utf-8")',
  'pdf_bytes = weasyprint.HTML(string=html_text, base_url=None, url_fetcher=blocked_url_fetcher).write_pdf()',
  'sys.stdout.buffer.write(pdf_bytes)',
  'sys.stdout.buffer.flush()',
].join('\n');

export class PdfTimeoutError extends Error {
  constructor(message = 'pdf render timed out') {
    super(message);
    this.name = 'PdfTimeoutError';
  }
}

export type RenderPdfFn = (html: string, signal: AbortSignal) => Promise<Buffer>;

export interface PdfRenderDeps {
  renderFn?: RenderPdfFn;
  timeoutMs?: number;
  maxConcurrency?: number;
  maxQueue?: number;
  maxHtmlBytes?: number;
}

class HttpError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

class ClientDisconnectedError extends Error {
  constructor() {
    super('client disconnected');
    this.name = 'ClientDisconnectedError';
  }
}

function sendJson(res: http.ServerResponse, status: number, payload: unknown, closeConnection = false): void {
  if (res.headersSent || res.writableEnded || res.destroyed) return;
  const headers: Record<string, string> = { 'content-type': 'application/json' };
  if (closeConnection) {
    headers.connection = 'close';
  }
  res.writeHead(status, headers);
  res.end(JSON.stringify(payload));
}

function readRequestBody(req: http.IncomingMessage, maxBytes: number): Promise<Buffer> {
  const rawCl = req.headers['content-length'];
  const cl = typeof rawCl === 'string' ? Number(rawCl) : Number.NaN;
  if (Number.isFinite(cl) && cl > maxBytes) {
    req.resume();
    return Promise.reject(new HttpError(413, `request body exceeds ${maxBytes} bytes`));
  }

  return new Promise<Buffer>((resolve, reject) => {
    const chunks: Buffer[] = [];
    let total = 0;
    let done = false;

    const cleanup = () => {
      req.off('data', onData);
      req.off('end', onEnd);
      req.off('error', onError);
      req.off('aborted', onAborted);
    };

    const onData = (chunk: Buffer) => {
      if (done) return;
      total += chunk.length;
      if (total > maxBytes) {
        done = true;
        chunks.length = 0;
        cleanup();
        req.resume();
        reject(new HttpError(413, `request body exceeds ${maxBytes} bytes`));
        return;
      }
      chunks.push(chunk);
    };

    const onEnd = () => {
      if (done) return;
      done = true;
      cleanup();
      resolve(Buffer.concat(chunks));
    };

    const onError = (err: Error) => {
      if (done) return;
      done = true;
      chunks.length = 0;
      cleanup();
      reject(err);
    };

    const onAborted = () => {
      if (done) return;
      done = true;
      chunks.length = 0;
      cleanup();
      reject(new ClientDisconnectedError());
    };

    req.on('data', onData);
    req.on('end', onEnd);
    req.on('error', onError);
    req.on('aborted', onAborted);
  });
}

async function extractHtmlFromRequest(req: http.IncomingMessage, maxHtmlBytes: number): Promise<string> {
  const rawCt = req.headers['content-type'] ?? '';
  const mediaType = rawCt.split(';')[0].trim().toLowerCase();

  if (mediaType === 'text/html') {
    const buf = await readRequestBody(req, maxHtmlBytes);
    let html: string;
    try {
      html = utf8Fatal.decode(buf);
    } catch {
      throw new HttpError(400, 'request body must be valid UTF-8');
    }
    if (!html.trim()) {
      throw new HttpError(400, 'html body cannot be empty');
    }
    return html;
  }

  if (mediaType === 'application/json') {
    const buf = await readRequestBody(req, maxHtmlBytes + JSON_ENVELOPE_OVERHEAD_BYTES);
    let parsed: unknown;
    try {
      parsed = JSON.parse(utf8Fatal.decode(buf));
    } catch {
      throw new HttpError(400, 'invalid JSON body');
    }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      throw new HttpError(400, 'JSON body must be an object');
    }
    const html = (parsed as { html?: unknown }).html;
    if (typeof html !== 'string') {
      throw new HttpError(400, 'html field must be a string');
    }
    if (Buffer.byteLength(html, 'utf8') > maxHtmlBytes) {
      throw new HttpError(413, `html exceeds ${maxHtmlBytes} bytes`);
    }
    if (!html.trim()) {
      throw new HttpError(400, 'html cannot be empty');
    }
    return html;
  }

  throw new HttpError(400, 'unsupported content-type; expected text/html or application/json');
}

export function renderWithWeasyPrint(html: string, signal: AbortSignal): Promise<Buffer> {
  if (signal.aborted) {
    return Promise.reject(new PdfTimeoutError('pdf render aborted'));
  }

  return new Promise<Buffer>((resolve, reject) => {
    const child = spawn('python3', ['-c', WEASYPRINT_PYTHON_SCRIPT], {
      stdio: ['pipe', 'pipe', 'pipe'],
      shell: false,
    });

    const stdoutChunks: Buffer[] = [];
    const stderrChunks: Buffer[] = [];
    let stderrBytes = 0;
    let settled = false;

    const cleanup = () => {
      signal.removeEventListener('abort', onAbort);
    };

    const fail = (err: Error) => {
      if (settled) return;
      settled = true;
      cleanup();
      reject(err);
    };

    const onAbort = () => {
      if (!child.killed) {
        child.kill('SIGKILL');
      }
    };

    signal.addEventListener('abort', onAbort, { once: true });

    child.stdout.on('data', (chunk: Buffer) => {
      stdoutChunks.push(chunk);
    });

    child.stderr.on('data', (chunk: Buffer) => {
      if (stderrBytes < MAX_STDERR_BYTES) {
        const slice = chunk.subarray(0, MAX_STDERR_BYTES - stderrBytes);
        stderrChunks.push(slice);
        stderrBytes += slice.length;
      }
    });

    child.stdin.on('error', () => {
      // Ignore EPIPE when child exits or is killed before stdin finishes flushing.
    });

    child.on('error', (err) => {
      fail(err);
    });

    child.on('close', (code) => {
      if (settled) return;
      settled = true;
      cleanup();
      if (signal.aborted) {
        reject(new PdfTimeoutError('pdf render timed out'));
        return;
      }
      if (code !== 0) {
        const errMsg = Buffer.concat(stderrChunks).toString('utf8').trim();
        reject(new Error(errMsg ? `weasyprint failed (exit ${code}): ${errMsg}` : `weasyprint failed with exit code ${code}`));
        return;
      }
      resolve(Buffer.concat(stdoutChunks));
    });

    child.stdin.end(html, 'utf8');
  });
}

interface QueueWaiter {
  grant: () => void;
}

export function createPdfRenderHandler(deps: PdfRenderDeps = {}) {
  const renderFn = deps.renderFn ?? renderWithWeasyPrint;
  const timeoutMs = deps.timeoutMs ?? DEFAULT_PDF_TIMEOUT_MS;
  const maxConcurrency = Math.max(1, deps.maxConcurrency ?? MAX_PDF_CONCURRENCY);
  const maxQueue = Math.max(0, deps.maxQueue ?? MAX_PDF_QUEUE);
  const maxHtmlBytes = Math.max(1, deps.maxHtmlBytes ?? MAX_PDF_HTML_BYTES);

  let active = 0;
  const queue: QueueWaiter[] = [];

  const releaseSlot = () => {
    const next = queue.shift();
    if (next) {
      next.grant();
    } else {
      active = Math.max(0, active - 1);
    }
  };

  const makeReleaser = () => {
    let released = false;
    return () => {
      if (released) return;
      released = true;
      releaseSlot();
    };
  };

  function acquireSlot(res: http.ServerResponse): Promise<() => void> {
    if (active < maxConcurrency) {
      active += 1;
      return Promise.resolve(makeReleaser());
    }
    if (queue.length >= maxQueue) {
      return Promise.reject(new HttpError(429, 'pdf render concurrency limit exceeded'));
    }

    return new Promise<() => void>((resolve, reject) => {
      let settled = false;
      const onResClose = () => {
        if (settled || res.writableEnded) return;
        settled = true;
        const idx = queue.indexOf(waiter);
        if (idx >= 0) queue.splice(idx, 1);
        reject(new ClientDisconnectedError());
      };

      const waiter: QueueWaiter = {
        grant: () => {
          if (settled) return;
          settled = true;
          res.off('close', onResClose);
          resolve(makeReleaser());
        },
      };

      queue.push(waiter);
      res.once('close', onResClose);
    });
  }

  async function runWithTimeout(html: string, res: http.ServerResponse): Promise<Buffer> {
    const ac = new AbortController();
    let timedOut = false;
    let timer: ReturnType<typeof setTimeout> | undefined;

    const onResClose = () => {
      if (!res.writableEnded) {
        ac.abort();
      }
    };
    res.once('close', onResClose);

    const renderPromise = Promise.resolve().then(() => renderFn(html, ac.signal));
    // Prevent unhandled rejection if timeout settles the race first.
    renderPromise.catch(() => {});

    const timeoutPromise = new Promise<never>((_, reject) => {
      timer = setTimeout(() => {
        timedOut = true;
        ac.abort();
        reject(new PdfTimeoutError(`pdf render exceeded ${timeoutMs}ms`));
      }, timeoutMs);
    });

    try {
      return await Promise.race([renderPromise, timeoutPromise]);
    } catch (err) {
      if (timedOut && !(err instanceof PdfTimeoutError)) {
        throw new PdfTimeoutError(`pdf render exceeded ${timeoutMs}ms`);
      }
      throw err;
    } finally {
      if (timer !== undefined) clearTimeout(timer);
      res.off('close', onResClose);
    }
  }

  return async (req: http.IncomingMessage, res: http.ServerResponse, url: URL): Promise<boolean> => {
    const method = (req.method ?? 'GET').toUpperCase();
    if (method !== 'POST' || url.pathname !== '/internal/render/pdf') {
      return false;
    }

    let release: (() => void) | undefined;
    try {
      const html = await extractHtmlFromRequest(req, maxHtmlBytes);
      release = await acquireSlot(res);
      const pdfBuf = await runWithTimeout(html, res);

      if (!Buffer.isBuffer(pdfBuf) || pdfBuf.length < PDF_MAGIC.length || !pdfBuf.subarray(0, PDF_MAGIC.length).equals(PDF_MAGIC)) {
        sendJson(res, 500, { error: 'rendered output is not a valid PDF' });
        return true;
      }

      if (!res.writableEnded && !res.destroyed) {
        res.writeHead(200, {
          'content-type': 'application/pdf',
          'cache-control': 'no-store',
          'content-length': String(pdfBuf.length),
        });
        res.end(pdfBuf);
      }
      return true;
    } catch (err) {
      if (err instanceof ClientDisconnectedError) {
        return true;
      }
      if (err instanceof PdfTimeoutError || (err instanceof Error && err.name === 'PdfTimeoutError')) {
        sendJson(res, 504, { error: err.message });
        return true;
      }
      if (err instanceof HttpError) {
        sendJson(res, err.status, { error: err.message }, err.status === 413);
        return true;
      }
      sendJson(res, 500, { error: err instanceof Error ? err.message : String(err) });
      return true;
    } finally {
      if (release) release();
    }
  };
}
