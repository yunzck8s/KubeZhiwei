import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { authorizeSidecarRequest } from '../src/filesApi.ts';
import {
  createPdfRenderHandler,
  DEFAULT_PDF_TIMEOUT_MS,
  MAX_PDF_CONCURRENCY,
  MAX_PDF_HTML_BYTES,
  MAX_PDF_QUEUE,
  WEASYPRINT_PYTHON_SCRIPT,
  type PdfRenderDeps,
} from '../src/pdfRenderer.ts';

async function withPdfServer(
  token: string,
  deps: PdfRenderDeps,
  fn: (baseUrl: string) => Promise<void>,
): Promise<void> {
  const handler = createPdfRenderHandler(deps);
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url ?? '/', `http://${req.headers.host ?? 'localhost'}`);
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
    await fn(baseUrl);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
}

test('exported PDF renderer constants match expected limits', () => {
  assert.equal(MAX_PDF_HTML_BYTES, 2 * 1024 * 1024);
  assert.equal(DEFAULT_PDF_TIMEOUT_MS, 25_000);
  assert.equal(MAX_PDF_CONCURRENCY, 2);
  assert.equal(MAX_PDF_QUEUE, 4);
});

test('POST /internal/render/pdf enforces Bearer auth via authorizeSidecarRequest (401 on missing/wrong token)', async () => {
  let called = false;
  await withPdfServer(
    'secret-pdf-token',
    {
      renderFn: async () => {
        called = true;
        return Buffer.from('%PDF-1.7\n%%EOF\n', 'ascii');
      },
    },
    async (baseUrl) => {
      const noAuth = await fetch(`${baseUrl}/internal/render/pdf`, {
        method: 'POST',
        headers: { 'content-type': 'text/html' },
        body: '<h1>Hi</h1>',
      });
      assert.equal(noAuth.status, 401);

      const wrongAuth = await fetch(`${baseUrl}/internal/render/pdf`, {
        method: 'POST',
        headers: {
          authorization: 'Bearer wrong-token',
          'content-type': 'text/html',
        },
        body: '<h1>Hi</h1>',
      });
      assert.equal(wrongAuth.status, 401);
      assert.equal(called, false);

      // Non-matching method falls through to 404
      const getResp = await fetch(`${baseUrl}/internal/render/pdf`, {
        method: 'GET',
        headers: { authorization: 'Bearer secret-pdf-token' },
      });
      assert.equal(getResp.status, 404);
    },
  );
});

test('POST /internal/render/pdf returns 200 PDF for text/html and application/json', async () => {
  const seenHtml: string[] = [];
  const fakePdf = Buffer.from('%PDF-1.7\n1 0 obj\n<<>>\nendobj\n%%EOF\n', 'ascii');

  await withPdfServer(
    'tok-200',
    {
      renderFn: async (html) => {
        seenHtml.push(html);
        return fakePdf;
      },
    },
    async (baseUrl) => {
      const htmlRes = await fetch(`${baseUrl}/internal/render/pdf`, {
        method: 'POST',
        headers: {
          authorization: 'Bearer tok-200',
          'content-type': 'text/html; charset=utf-8',
        },
        body: '<!doctype html><html><body><h1>告警报告</h1></body></html>',
      });
      assert.equal(htmlRes.status, 200);
      assert.equal(htmlRes.headers.get('content-type'), 'application/pdf');
      assert.equal(htmlRes.headers.get('cache-control'), 'no-store');
      assert.equal(htmlRes.headers.get('content-length'), String(fakePdf.length));
      const htmlBuf = Buffer.from(await htmlRes.arrayBuffer());
      assert.deepEqual(htmlBuf, fakePdf);

      const jsonRes = await fetch(`${baseUrl}/internal/render/pdf`, {
        method: 'POST',
        headers: {
          authorization: 'Bearer tok-200',
          'content-type': 'application/json',
        },
        body: JSON.stringify({ html: '<html><body>JSON PDF</body></html>' }),
      });
      assert.equal(jsonRes.status, 200);
      assert.equal(jsonRes.headers.get('content-type'), 'application/pdf');
      assert.equal(jsonRes.headers.get('cache-control'), 'no-store');
      assert.equal(jsonRes.headers.get('content-length'), String(fakePdf.length));
      const jsonBuf = Buffer.from(await jsonRes.arrayBuffer());
      assert.deepEqual(jsonBuf, fakePdf);

      assert.deepEqual(seenHtml, [
        '<!doctype html><html><body><h1>告警报告</h1></body></html>',
        '<html><body>JSON PDF</body></html>',
      ]);
    },
  );
});

test('POST /internal/render/pdf returns 400 on empty/whitespace HTML and invalid payloads', async () => {
  await withPdfServer(
    'tok-400',
    {
      renderFn: async () => Buffer.from('%PDF-1.7\n', 'ascii'),
    },
    async (baseUrl) => {
      for (const reqInit of [
        { headers: { 'content-type': 'text/html' }, body: '   \n\t  ' },
        { headers: { 'content-type': 'application/json' }, body: JSON.stringify({ html: '  \n ' }) },
        { headers: { 'content-type': 'application/json' }, body: JSON.stringify({ html: 123 }) },
        { headers: { 'content-type': 'application/json' }, body: '{bad-json' },
        { headers: { 'content-type': 'text/plain' }, body: '<h1>hello</h1>' },
      ]) {
        const resp = await fetch(`${baseUrl}/internal/render/pdf`, {
          method: 'POST',
          headers: { authorization: 'Bearer tok-400', ...reqInit.headers },
          body: reqInit.body,
        });
        assert.equal(resp.status, 400);
        const data = (await resp.json()) as { error?: unknown };
        assert.equal(typeof data.error, 'string');
        assert.ok((data.error as string).length > 0);
      }
    },
  );
});

test('POST /internal/render/pdf returns 413 on oversized text/html and application/json payloads', async () => {
  await withPdfServer(
    'tok-413',
    {
      maxHtmlBytes: 128,
      renderFn: async () => Buffer.from('%PDF-1.7\n', 'ascii'),
    },
    async (baseUrl) => {
      const oversizedHtml = '<html>' + 'a'.repeat(200) + '</html>';
      const r1 = await fetch(`${baseUrl}/internal/render/pdf`, {
        method: 'POST',
        headers: {
          authorization: 'Bearer tok-413',
          'content-type': 'text/html',
        },
        body: oversizedHtml,
      });
      assert.equal(r1.status, 413);
      const j1 = (await r1.json()) as { error?: unknown };
      assert.equal(typeof j1.error, 'string');

      const r2 = await fetch(`${baseUrl}/internal/render/pdf`, {
        method: 'POST',
        headers: {
          authorization: 'Bearer tok-413',
          'content-type': 'application/json',
        },
        body: JSON.stringify({ html: oversizedHtml }),
      });
      assert.equal(r2.status, 413);
      const j2 = (await r2.json()) as { error?: unknown };
      assert.equal(typeof j2.error, 'string');
    },
  );
});

test('POST /internal/render/pdf limits concurrency + queue and returns 429 on overflow', async () => {
  const waiters: Array<() => void> = [];
  let inFlight = 0;
  let maxObservedInFlight = 0;

  await withPdfServer(
    'tok-429',
    {
      maxConcurrency: MAX_PDF_CONCURRENCY,
      maxQueue: MAX_PDF_QUEUE,
      timeoutMs: 5_000,
      renderFn: async () => {
        inFlight += 1;
        maxObservedInFlight = Math.max(maxObservedInFlight, inFlight);
        try {
          await new Promise<void>((resolve) => {
            waiters.push(resolve);
          });
          return Buffer.from('%PDF-1.7\n%%EOF\n', 'ascii');
        } finally {
          inFlight -= 1;
        }
      },
    },
    async (baseUrl) => {
      const sendOne = (i: number) =>
        fetch(`${baseUrl}/internal/render/pdf`, {
          method: 'POST',
          headers: {
            authorization: 'Bearer tok-429',
            'content-type': 'text/html',
          },
          body: `<p>req-${i}</p>`,
        });

      // Fill maxConcurrency (2) + maxQueue (4) = 6 in-flight requests.
      const pending = Array.from({ length: MAX_PDF_CONCURRENCY + MAX_PDF_QUEUE }, (_, i) => sendOne(i));

      // Wait until active slots are engaged and remaining 4 are queued.
      await new Promise((r) => setTimeout(r, 40));
      assert.equal(inFlight, MAX_PDF_CONCURRENCY);

      // 7th request overflows queue -> immediate 429
      const overflow = await sendOne(99);
      assert.equal(overflow.status, 429);
      const errBody = (await overflow.json()) as { error?: unknown };
      assert.equal(typeof errBody.error, 'string');

      // Drain all 6 blocked renders cleanly
      while (waiters.length > 0 || inFlight > 0) {
        const release = waiters.shift();
        if (release) release();
        else await new Promise((r) => setTimeout(r, 10));
      }

      const results = await Promise.all(pending);
      for (const r of results) {
        assert.equal(r.status, 200);
      }
      assert.equal(maxObservedInFlight, MAX_PDF_CONCURRENCY);
    },
  );
});

test('POST /internal/render/pdf returns 504 on timeout and aborts render signal', async () => {
  let sawAbort = false;

  await withPdfServer(
    'tok-504',
    {
      timeoutMs: 40,
      renderFn: async (_html, signal) =>
        new Promise<Buffer>((resolve, reject) => {
          signal.addEventListener(
            'abort',
            () => {
              sawAbort = true;
              reject(new Error('aborted'));
            },
            { once: true },
          );
          setTimeout(() => resolve(Buffer.from('%PDF-1.7\n', 'ascii')), 2_000);
        }),
    },
    async (baseUrl) => {
      const resp = await fetch(`${baseUrl}/internal/render/pdf`, {
        method: 'POST',
        headers: {
          authorization: 'Bearer tok-504',
          'content-type': 'text/html',
        },
        body: '<p>slow</p>',
      });
      assert.equal(resp.status, 504);
      assert.equal(sawAbort, true);
      const body = (await resp.json()) as { error?: unknown };
      assert.equal(typeof body.error, 'string');
    },
  );
});

test('POST /internal/render/pdf returns 500 when render output lacks %PDF- magic prefix', async () => {
  await withPdfServer(
    'tok-500',
    {
      renderFn: async () => Buffer.from('<html>not a pdf</html>', 'utf8'),
    },
    async (baseUrl) => {
      const resp = await fetch(`${baseUrl}/internal/render/pdf`, {
        method: 'POST',
        headers: {
          authorization: 'Bearer tok-500',
          'content-type': 'text/html',
        },
        body: '<p>hello</p>',
      });
      assert.equal(resp.status, 500);
      const body = (await resp.json()) as { error?: unknown };
      assert.equal(typeof body.error, 'string');
    },
  );
});

test('WEASYPRINT_PYTHON_SCRIPT blocks all external/local URLs and sidecar spawns with shell: false', () => {
  assert.match(WEASYPRINT_PYTHON_SCRIPT, /def blocked_url_fetcher\(/);
  // Extract blocked_url_fetcher body and confirm it unconditionally raises ValueError
  const fnMatch = /def blocked_url_fetcher\([^)]*\):\n((?:[ \t]+.*\n?)*)/.exec(WEASYPRINT_PYTHON_SCRIPT);
  assert.ok(fnMatch, 'blocked_url_fetcher definition must exist');
  const fnBody = fnMatch[1];
  assert.match(fnBody, /raise ValueError\(/);
  assert.doesNotMatch(fnBody, /default_url_fetcher|return\s+/);
  for (const scheme of ['http://', 'https://', 'file://']) {
    assert.ok(scheme.length > 0);
    // Unconditional raise rejects http://, https://, file://, ftp://, etc.
    assert.doesNotMatch(fnBody, new RegExp(scheme.replace('://', ''), 'i'));
  }

  assert.match(WEASYPRINT_PYTHON_SCRIPT, /sys\.stdin\.buffer\.read\(\)/);
  assert.match(WEASYPRINT_PYTHON_SCRIPT, /weasyprint\.HTML\([^)]*base_url=None/);
  assert.match(WEASYPRINT_PYTHON_SCRIPT, /weasyprint\.HTML\([^)]*url_fetcher=blocked_url_fetcher/);
  assert.match(WEASYPRINT_PYTHON_SCRIPT, /\.write_pdf\(\)/);
  assert.match(WEASYPRINT_PYTHON_SCRIPT, /sys\.stdout\.buffer\.write\(/);

  const rendererSrc = readFileSync(join(import.meta.dirname, '..', 'src', 'pdfRenderer.ts'), 'utf8');
  assert.match(rendererSrc, /spawn\('python3',\s*\['-c',\s*WEASYPRINT_PYTHON_SCRIPT\],\s*\{\s*stdio:\s*\['pipe',\s*'pipe',\s*'pipe'\],\s*shell:\s*false,?\s*\}/);
  assert.doesNotMatch(rendererSrc, /shell:\s*true/);

  const indexSrc = readFileSync(join(import.meta.dirname, '..', 'src', 'index.ts'), 'utf8');
  const authIdx = indexSrc.indexOf('authorizeSidecarRequest(req, res, config.token)');
  const filesIdx = indexSrc.indexOf('filesApiHandler(req, res, url)');
  const pdfIdx = indexSrc.indexOf('pdfRenderHandler(req, res, url)');
  assert.ok(authIdx >= 0 && filesIdx > authIdx && pdfIdx > filesIdx, 'pdfRenderHandler must be wired after authorizeSidecarRequest and filesApiHandler');
});
