import { afterEach, describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { existsSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (
      (specifier.startsWith('./') || specifier.startsWith('../')) &&
      !/\.[a-z]+$/i.test(specifier) &&
      context.parentURL?.startsWith('file://')
    ) {
      const parentDir = dirname(fileURLToPath(context.parentURL))
      const candidate = resolve(parentDir, `${specifier}.ts`)
      if (existsSync(candidate)) {
        return nextResolve(pathToFileURL(candidate).href, context)
      }
    }
    return nextResolve(specifier, context)
  },
})

const { ApiError } = await import('../src/api/client.ts')
const {
  STDIO_COMMAND_TEMPLATES,
  createExternalMcpServer,
  formatCatalogSchemaPrefix,
  isAllowlistedStdioTemplate,
  isExternalMcpConflictError,
  listExternalMcpServers,
  normalizeDirectToolsMode,
  normalizeToolList,
  resolveExternalMcpHealthStatus,
  updateExternalMcpServer,
  validateExternalMcpServerInput,
} = await import('../src/api/aiExternalMcp.ts')

const origFetch = globalThis.fetch
const origLocalStorage = globalThis.localStorage

interface CapturedReq {
  url: string
  method: string
  body: unknown
}

function installFetchStub(handler: (url: string, init?: RequestInit) => Response): CapturedReq[] {
  const captured: CapturedReq[] = []
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
  })
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    captured.push({
      url,
      method: init?.method ?? 'GET',
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
    })
    return handler(url, init)
  }) as typeof fetch
  return captured
}

afterEach(() => {
  globalThis.fetch = origFetch
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: origLocalStorage })
})

describe('aiExternalMcp API client and strict guards', () => {
  it('lists servers from { items }, { servers }, or raw array, maps Go field names, and strips any echoed secrets', async () => {
    let mode: 'items' | 'servers' | 'array' = 'items'
    installFetchStub(() => {
      const leaked = {
        id: 'mcp-1',
        name: 'cmdb-ro',
        transport: 'streamable_http',
        endpoint_url: 'https://cmdb.internal/mcp',
        direct_tools_mode: 'allowlist',
        direct_tools: ['cmdb_get'],
        approved_readonly_tools: ['cmdb_get'],
        health_status: 'degraded',
        health_error: 'timeout probing /mcp',
        visible_users: ['alice'],
        visible_clusters: ['c1'],
        idle_timeout_sec: 600,
        has_secret: true,
        auth_secret: 'TOP_SECRET_LEAK',
        auth_secret_enc: 'enc:v2:secret',
        enabled: true,
        revision: 3,
      }
      if (mode === 'items') return Response.json({ msg: 'ok', data: { items: [leaked], can_manage: true } })
      if (mode === 'servers') return Response.json({ msg: 'ok', data: { servers: [leaked] } })
      return Response.json({ msg: 'ok', data: [leaked] })
    })

    for (const m of ['items', 'servers', 'array'] as const) {
      mode = m
      const res = await listExternalMcpServers()
      assert.equal(res.items.length, 1)
      assert.equal(res.items[0].endpoint_url, 'https://cmdb.internal/mcp')
      assert.equal(res.items[0].has_secret, true)
      assert.equal(res.items[0].direct_tools_mode, 'allowlist')
      assert.deepEqual(res.items[0].direct_tools, ['cmdb_get'])
      assert.equal(res.items[0].health_error, 'timeout probing /mcp')
      assert.deepEqual(res.items[0].visible_users, ['alice'])
      assert.deepEqual(res.items[0].visible_clusters, ['c1'])
      assert.equal('auth_secret' in res.items[0], false)
      assert.equal('auth_secret_enc' in res.items[0], false)
    }

    // Legacy alias fallback (endpoint, direct_tool_allowlist, health_reason, cluster_scope, user_scope)
    installFetchStub(() =>
      Response.json({
        msg: 'ok',
        data: {
          items: [
            {
              id: 'mcp-legacy',
              name: 'legacy-ro',
              transport: 'sse',
              endpoint: 'https://legacy.internal/sse',
              direct_tools_mode: 'allowlist',
              direct_tool_allowlist: ['legacy_tool'],
              approved_readonly_tools: [],
              health_status: 'unhealthy',
              health_reason: 'legacy err',
              cluster_scope: ['qatest'],
              user_scope: ['bob'],
              idle_timeout_sec: 600,
              has_secret: false,
              enabled: true,
              revision: 1,
            },
          ],
        },
      }),
    )
    const legacy = await listExternalMcpServers()
    assert.equal(legacy.items[0].endpoint_url, 'https://legacy.internal/sse')
    assert.deepEqual(legacy.items[0].direct_tools, ['legacy_tool'])
    assert.equal(legacy.items[0].health_error, 'legacy err')
    assert.deepEqual(legacy.items[0].visible_clusters, ['qatest'])
    assert.deepEqual(legacy.items[0].visible_users, ['bob'])
  })

  it('sends Go wire fields (endpoint_url, direct_tools, visible_users, visible_clusters) on create/update', async () => {
    const reqs = installFetchStub((url, init) => {
      if ((init?.method ?? 'GET') === 'POST') {
        return Response.json({
          msg: 'ok',
          data: { id: 'mcp-http', name: 'prom-ro', transport: 'streamable_http', endpoint_url: 'https://prom.internal/mcp', direct_tools_mode: 'allowlist', direct_tools: ['prom_query'], approved_readonly_tools: ['prom_query'], idle_timeout_sec: 600, has_secret: true, enabled: true, revision: 1 },
        })
      }
      assert.equal(url, '/api/agent/external-mcp-servers/mcp-http')
      return Response.json({
        msg: 'ok',
        data: { id: 'mcp-http', name: 'prom-ro', transport: 'streamable_http', endpoint_url: 'https://prom2.internal/mcp', direct_tools_mode: 'allowlist', direct_tools: ['prom_query'], approved_readonly_tools: ['prom_query'], idle_timeout_sec: 300, has_secret: true, enabled: false, revision: 2 },
      })
    })

    await createExternalMcpServer({
      name: 'prom-ro',
      transport: 'streamable_http',
      endpoint_url: 'https://prom.internal/mcp',
      direct_tools_mode: 'allowlist',
      direct_tools: ['prom_query'],
      approved_readonly_tools: ['prom_query'],
      visible_users: ['alice'],
      visible_clusters: ['c1'],
      idle_timeout_sec: 600,
      enabled: true,
      auth_secret: 'tok-1',
    })
    const postBody = reqs[0].body as Record<string, unknown>
    assert.equal(postBody.endpoint_url, 'https://prom.internal/mcp')
    assert.equal('endpoint' in postBody, false)
    assert.deepEqual(postBody.direct_tools, ['prom_query'])
    assert.equal('direct_tool_allowlist' in postBody, false)
    assert.deepEqual(postBody.visible_users, ['alice'])
    assert.deepEqual(postBody.visible_clusters, ['c1'])

    await updateExternalMcpServer('mcp-http', {
      endpoint_url: 'https://prom2.internal/mcp',
      enabled: false,
      idle_timeout_sec: 300,
      auth_secret: '   ',
      expected_revision: 1,
    })
    const putBody = reqs[1].body as Record<string, unknown>
    assert.equal(putBody.endpoint_url, 'https://prom2.internal/mcp')
    assert.equal(putBody.expected_revision, 1)
    assert.equal('auth_secret' in putBody, false)
  })

  it('creates and updates servers with CAS expected_revision and omits empty auth_secret', async () => {
    const reqs = installFetchStub((url, init) => {
      if ((init?.method ?? 'GET') === 'POST') {
        return Response.json({
          msg: 'ok',
          data: { id: 'mcp-2', name: 'git-ro', transport: 'stdio', command_template_id: 'readonly-git-mcp', direct_tools_mode: 'search', approved_readonly_tools: [], idle_timeout_sec: 600, has_secret: false, enabled: true, revision: 1 },
        })
      }
      assert.equal(url, '/api/agent/external-mcp-servers/mcp-2')
      return Response.json({
        msg: 'ok',
        data: { id: 'mcp-2', name: 'git-ro', transport: 'stdio', command_template_id: 'readonly-git-mcp', direct_tools_mode: 'search', approved_readonly_tools: ['git_log'], idle_timeout_sec: 300, has_secret: true, enabled: false, revision: 2 },
      })
    })

    const created = await createExternalMcpServer({
      name: 'git-ro',
      transport: 'stdio',
      command_template_id: 'readonly-git-mcp',
      direct_tools_mode: 'search',
      idle_timeout_sec: 600,
      enabled: true,
    })
    assert.equal(created.revision, 1)

    const updated = await updateExternalMcpServer('mcp-2', {
      enabled: false,
      idle_timeout_sec: 300,
      approved_readonly_tools: ['git_log'],
      auth_secret: '   ',
      expected_revision: 1,
    })
    assert.equal(updated.revision, 2)
    assert.equal((reqs[1].body as Record<string, unknown>).expected_revision, 1)
    assert.equal('auth_secret' in (reqs[1].body as Record<string, unknown>), false)
  })

  it('strictly blocks stdio free-text commands and non-allowlisted templates before fetch', async () => {
    assert.deepEqual(
      STDIO_COMMAND_TEMPLATES.map((t) => t.id),
      ['readonly-cmdb-mcp', 'readonly-git-mcp', 'readonly-docs-mcp'],
    )
    assert.equal(isAllowlistedStdioTemplate('readonly-cmdb-mcp'), true)
    assert.equal(isAllowlistedStdioTemplate('npx -y malicious'), false)

    const reqs = installFetchStub(() => Response.json({ msg: 'ok', data: {} }))

    await assert.rejects(
      () =>
        createExternalMcpServer({
          name: 'bad-free-text',
          transport: 'stdio',
          command_template_id: 'readonly-cmdb-mcp',
          command: '/bin/sh -c id',
          direct_tools_mode: 'search',
          idle_timeout_sec: 600,
          enabled: false,
        }),
      /禁止自由文本命令/,
    )
    await assert.rejects(
      () =>
        createExternalMcpServer({
          name: 'bad-template',
          transport: 'stdio',
          command_template_id: 'arbitrary-mcp',
          direct_tools_mode: 'search',
          idle_timeout_sec: 600,
          enabled: false,
        }),
      /受管命令模板/,
    )
    await assert.rejects(
      () =>
        updateExternalMcpServer('mcp-1', {
          command: 'curl evil.com',
          expected_revision: 1,
        }),
      /禁止自由文本命令/,
    )
    await assert.rejects(
      () =>
        updateExternalMcpServer('mcp-1', {
          transport: 'stdio',
          command_template_id: 'readonly-docs-mcp',
          args: ['--exec'],
          expected_revision: 1,
        }),
      /禁止自由文本命令/,
    )

    assert.equal(reqs.length, 0)
  })

  it('validates HTTP/SSE URLs, allowlist mode, timeout bounds, and helpers', () => {
    assert.ok(validateExternalMcpServerInput({ name: 'x', transport: 'sse', endpoint_url: 'ftp://bad', direct_tools_mode: 'search', idle_timeout_sec: 600, enabled: false }, { isCreate: true }))
    assert.ok(validateExternalMcpServerInput({ name: 'x', transport: 'streamable_http', endpoint_url: 'https://a/mcp', direct_tools_mode: 'allowlist', direct_tools: [], idle_timeout_sec: 600, enabled: false }, { isCreate: true }))
    assert.ok(validateExternalMcpServerInput({ name: 'x', transport: 'streamable_http', endpoint_url: 'https://a/mcp', direct_tools_mode: 'search', idle_timeout_sec: 0, enabled: false }, { isCreate: true }))
    assert.equal(validateExternalMcpServerInput({ name: 'x', transport: 'streamable_http', endpoint_url: 'https://a/mcp', direct_tools_mode: 'allowlist', direct_tools: ['tool_a'], idle_timeout_sec: 600, enabled: true }, { isCreate: true }), null)

    assert.equal(normalizeDirectToolsMode(false), 'false')
    assert.equal(normalizeDirectToolsMode(true), 'true')
    assert.equal(normalizeDirectToolsMode(['a']), 'allowlist')
    assert.equal(normalizeDirectToolsMode('search'), 'search')
    assert.deepEqual(normalizeToolList('a, b\n c；a'), ['a', 'b', 'c'])
    assert.equal(formatCatalogSchemaPrefix('abcdef1234567890'), 'abcdef123456')
    assert.equal(formatCatalogSchemaPrefix(''), '—')
    assert.equal(resolveExternalMcpHealthStatus({ enabled: false, health_status: 'healthy' }), 'disabled')
    assert.equal(resolveExternalMcpHealthStatus({ enabled: true, health_status: 'ok' }), 'healthy')
    assert.equal(resolveExternalMcpHealthStatus({ enabled: true, health_status: 'degraded' }), 'degraded')
    assert.equal(isExternalMcpConflictError(new ApiError('conflict', 409)), true)
    assert.equal(isExternalMcpConflictError(new ApiError('bad', 400)), false)
  })
})
