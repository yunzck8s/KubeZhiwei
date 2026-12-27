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
  TargetedSteerError,
  executeSessionCommand,
  getSessionCapabilities,
  isArchiveForbiddenError,
  isArchiveGoneError,
  isArchiveNotFoundError,
  isTaskNotActiveError,
  listAgentPlugins,
  listSessionReviews,
  listSessionTasks,
  recallSessionArchive,
  recordExperienceReference,
  steerSession,
  updateAgentPlugin,
} = await import('../src/api/aiPlugins.ts')

const origFetch = globalThis.fetch
const origLocalStorage = globalThis.localStorage

interface CapturedReq {
  url: string
  method: string
  body: unknown
}

function installFetchStub(
  handler: (url: string, init?: RequestInit) => Response,
): CapturedReq[] {
  const captured: CapturedReq[] = []
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      getItem: () => null,
      setItem: () => {},
      removeItem: () => {},
    },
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
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: origLocalStorage,
  })
})

describe('aiPlugins API client', () => {
  it('lists and updates plugins with expected_revision', async () => {
    const reqs = installFetchStub((url) => {
      if (url === '/api/agent/plugins') {
        return Response.json({
          msg: 'ok',
          data: {
            plugins: [{ plugin_id: 'tool-search', enabled: true, revision: 2, config: {}, slash_commands: ['/tools'] }],
            sidecar_compat: { min_version: '1.0.0', protocol: 'v1' },
          },
        })
      }
      return Response.json({ msg: 'ok', data: { plugin_id: 'tool-search', enabled: false, revision: 3 } })
    })

    const list = await listAgentPlugins()
    assert.equal(list.plugins.length, 1)
    assert.equal(list.plugins[0].plugin_id, 'tool-search')

    const updated = await updateAgentPlugin('tool-search', { enabled: false, expected_revision: 2 })
    assert.equal(updated.revision, 3)

    assert.deepEqual(reqs, [
      { url: '/api/agent/plugins', method: 'GET', body: undefined },
      {
        url: '/api/agent/plugins/tool-search',
        method: 'PUT',
        body: { enabled: false, expected_revision: 2 },
      },
    ])
  })

  it('fetches session capabilities and executes slash commands', async () => {
    const reqs = installFetchStub((url) => {
      if (url.endsWith('/capabilities')) {
        return Response.json({
          msg: 'ok',
          data: {
            session_id: 'sess-1',
            slash_commands: [{ name: 'tools', usage: '/tools [query]', description: '查看可用工具', available: true }],
            plugins: [],
          },
        })
      }
      return Response.json({
        msg: 'ok',
        data: { summary: '共 12 个工具', data: { count: 12 } },
      })
    })

    const caps = await getSessionCapabilities('sess/1')
    assert.equal(caps.slash_commands[0].name, 'tools')

    const res = await executeSessionCommand('sess/1', {
      command: 'tools',
      args: 'pod',
      request_id: 'req-42',
    })
    assert.equal(res.summary, '共 12 个工具')

    assert.deepEqual(reqs, [
      { url: '/api/agent/sessions/sess%2F1/capabilities', method: 'GET', body: undefined },
      {
        url: '/api/agent/sessions/sess%2F1/commands',
        method: 'POST',
        body: { command: 'tools', args: 'pod', request_id: 'req-42' },
      },
    ])
  })

  it('recalls session archives and classifies 403/404/410 errors accurately', async () => {
    const reqs = installFetchStub(() =>
      Response.json({
        msg: 'ok',
        data: {
          ref_id: 'ref_abc123',
          source_tool: 'get_pod_logs',
          kind: 'log',
          content: 'OOMKilled',
          offset: 0,
          next_offset: 8192,
          returned_bytes: 9,
          total_bytes: 16384,
          source_truncated: true,
          sha256: 'deadbeef0000',
          expires_at: '2026-12-24T00:00:00Z',
        },
      }),
    )

    const slice = await recallSessionArchive('s1', { ref_id: 'ref_abc123', keyword: 'OOM', offset: 0, limit: 8192 })
    assert.equal(slice.next_offset, 8192)
    assert.equal(slice.source_truncated, true)
    assert.deepEqual(reqs[0], {
      url: '/api/agent/sessions/s1/archives/recall',
      method: 'POST',
      body: { ref_id: 'ref_abc123', keyword: 'OOM', offset: 0, limit: 8192 },
    })

    for (const status of [403, 404, 410] as const) {
      installFetchStub(() => Response.json({ msg: `err ${status}` }, { status }))
      await assert.rejects(
        () => recallSessionArchive('s1', { ref_id: 'ref_abc123' }),
        (err: unknown) => {
          assert.ok(err instanceof ApiError)
          assert.equal(isArchiveForbiddenError(err), status === 403)
          assert.equal(isArchiveNotFoundError(err), status === 404)
          assert.equal(isArchiveGoneError(err), status === 410)
          return true
        },
      )
    }
  })

  it('sends targeted steer with target_task_id and preserves 409 task_not_active', async () => {
    const reqs = installFetchStub(() =>
      Response.json(
        { error: 'task_not_active', msg: '子代理任务已结束' },
        { status: 409 },
      ),
    )

    await assert.rejects(
      () =>
        steerSession({
          session_id: 's1',
          turn_id: 't1',
          message: '请优先查 nginx',
          mode: 'steer',
          target_task_id: 'task-sub-1',
        }),
      (err: unknown) => {
        assert.ok(err instanceof TargetedSteerError)
        assert.equal(err.status, 409)
        assert.equal(err.code, 'task_not_active')
        assert.equal(isTaskNotActiveError(err), true)
        return true
      },
    )

    assert.deepEqual(reqs[0], {
      url: '/api/agent/chat/steer',
      method: 'POST',
      body: {
        session_id: 's1',
        turn_id: 't1',
        message: '请优先查 nginx',
        mode: 'steer',
        target_task_id: 'task-sub-1',
      },
    })
  })

  it('uses reviewed versions for conflict decisions, rollback, restore and session policy changes', async () => {
    const { listMemoryRevisions, resolveMemoryConflict, restoreMemory, rollbackMemory, setSessionMemoryPolicy } =
      await import('../src/api/aiMemory.ts')
    const reqs = installFetchStub((url) => {
      if (url.includes('/revisions?')) return Response.json({ data: [{ op: 'correct', revision: 4 }] })
      if (url.includes('/mb-1/')) return Response.json({ msg: 'conflict' }, { status: 409 })
      if (url.includes('/sessions/')) return Response.json({ data: { memory_disabled: true, policy_revision: 8 } })
      return Response.json({ data: { revision: 5 } })
    })
    const revisions = await listMemoryRevisions('mb-2', 5)
    assert.deepEqual(revisions, [{ op: 'correct', revision: 4 }])
    await resolveMemoryConflict('mb-2', 4, 'accept_proposed')
    await assert.rejects(() => resolveMemoryConflict('mb-1', 4, 'keep_mine'),
      (err) => err instanceof ApiError && err.status === 409)
    await restoreMemory('a/b', 5)
    await rollbackMemory('a/b', 6, 2)
    assert.deepEqual(await setSessionMemoryPolicy('s/1', true, 7), { memory_disabled: true, policy_revision: 8 })
    assert.deepEqual(reqs, [
      { url: '/api/agent/memories/personal/mb-2/revisions?limit=50&before_revision=5', method: 'GET', body: undefined },
      { url: '/api/agent/memories/personal/mb-2/resolve-conflict', method: 'POST', body: { decision: 'accept_proposed', expected_revision: 4 } },
      { url: '/api/agent/memories/personal/mb-1/resolve-conflict', method: 'POST', body: { decision: 'keep_mine', expected_revision: 4 } },
      { url: '/api/agent/memories/personal/a%2Fb/restore', method: 'POST', body: { confirm_content: true, expected_revision: 5 } },
      { url: '/api/agent/memories/personal/a%2Fb/rollback', method: 'POST', body: { expected_revision: 6, target_revision: 2 } },
      { url: '/api/agent/sessions/s%2F1/memory', method: 'PUT', body: { memory_disabled: true, expected_revision: 7 } },
    ])
  })

  it('records experience reference events and lists session tasks/reviews', async () => {
    const reqs = installFetchStub((url) => {
      if (url.endsWith('/tasks')) {
        return Response.json({ msg: 'ok', data: { items: [{ task_id: 'tk-1', status: 'verifying' }] } })
      }
      if (url.endsWith('/reviews')) {
        return Response.json({ msg: 'ok', data: [{ review_id: 'rv-1', verdict: 'pass' }] })
      }
      return Response.json({ msg: 'ok', data: { recorded: true } })
    })

    await recordExperienceReference('exp-1', { session_id: 's1', turn_id: 't1', event_type: 'cite', expected_revision: 5 })
    const tasks = await listSessionTasks('s1')
    const reviews = await listSessionReviews('s1')

    assert.equal(tasks[0].task_id, 'tk-1')
    assert.equal(reviews[0].verdict, 'pass')
    assert.deepEqual(reqs, [
      {
        url: '/api/agent/experiences/exp-1/reference',
        method: 'POST',
        body: { session_id: 's1', turn_id: 't1', event_type: 'cite', expected_revision: 5 },
      },
      { url: '/api/agent/sessions/s1/tasks', method: 'GET', body: undefined },
      { url: '/api/agent/sessions/s1/reviews', method: 'GET', body: undefined },
    ])
  })
})
