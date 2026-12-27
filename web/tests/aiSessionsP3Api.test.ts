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
  branchSession,
  cancelSessionWatch,
  classifyPluginGroup,
  createSessionCheckpoint,
  createSessionWatch,
  diffSessionCheckpoint,
  formatBytesCompact,
  formatSkippedItem,
  getSessionTree,
  isBranchConflictError,
  isHashConflictError,
  isLegacyReadonlyError,
  isP3DrawerSlashCommand,
  isPluginConflictError,
  isTurnActiveError,
  listSessionCheckpoints,
  listSessionWatches,
  resolveExpectedHashes,
  resolveForkedSessionId,
  resolvePluginEffectiveStatus,
  resolveProtectionCheckpointId,
  restoreSessionCheckpoint,
} = await import('../src/api/aiSessionsP3.ts')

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

describe('aiSessionsP3 API client and helpers', () => {
  it('classifies plugin groups and effective statuses cleanly', () => {
    assert.equal(classifyPluginGroup({ plugin_id: 'tool-search', category: 'context' }), 'context')
    assert.equal(classifyPluginGroup({ plugin_id: 'expert-registry', category: 'experts' }), 'experts')
    assert.equal(classifyPluginGroup({ plugin_id: 'memory-dream', category: 'memory' }), 'memory')
    assert.equal(classifyPluginGroup({ plugin_id: 'commands', category: 'commands' }), 'session')
    assert.equal(classifyPluginGroup({ plugin_id: 'telemetry-otel', category: 'observability' }), 'external')

    assert.equal(
      resolvePluginEffectiveStatus({
        plugin_id: 'a',
        display_name: 'A',
        description: '',
        category: 'context',
        default_enabled: false,
        user_visible: true,
        slash_commands: [],
        sidecar_min_version: '1.0.0',
        enabled: false,
        config: {},
        revision: 0,
      }),
      'disabled',
    )
    assert.equal(
      resolvePluginEffectiveStatus({
        plugin_id: 'b',
        display_name: 'B',
        description: '',
        category: 'experts',
        default_enabled: true,
        user_visible: true,
        slash_commands: [],
        sidecar_min_version: '1.0.0',
        enabled: true,
        circuit_breaker_reason: 'error rate exceeded',
        config: {},
        revision: 1,
      }),
      'degraded',
    )
    assert.equal(
      resolvePluginEffectiveStatus({
        plugin_id: 'c',
        display_name: 'C',
        description: '',
        category: 'external',
        default_enabled: true,
        user_visible: true,
        slash_commands: [],
        sidecar_min_version: '1.0.0',
        enabled: true,
        effective_status: 'incompatible',
        config: {},
        revision: 1,
      }),
      'incompatible',
    )
  })

  it('fetches session tree and submits fork/switch branch payloads with CAS', async () => {
    const reqs = installFetchStub((url) => {
      if (url.endsWith('/tree')) {
        return Response.json({
          msg: 'ok',
          data: {
            session_id: 'pi:s1',
            nodes: [{ entry_id: 'e1', parent_id: null, seq: 1, entry_type: 'message', role: 'user' }],
            active_leaf_entry_id: 'e1',
            branch_revision: 2,
            branched: false,
            active_ancestor_ids: ['e1'],
          },
        })
      }
      return Response.json({
        msg: 'ok',
        data: { mode: 'switch', session_id: 'pi:s1', active_leaf_entry_id: 'e1', branch_revision: 3, branched: true },
      })
    })

    const tree = await getSessionTree('pi:s1')
    assert.equal(tree.branch_revision, 2)
    await branchSession('pi:s1', { mode: 'fork', entry_id: 'e1' })
    await branchSession('pi:s1', { mode: 'switch', entry_id: 'e1', expected_leaf: 'e2', revision: 2 })

    assert.deepEqual(reqs, [
      { url: '/api/agent/sessions/pi%3As1/tree', method: 'GET', body: undefined },
      { url: '/api/agent/sessions/pi%3As1/branch', method: 'POST', body: { mode: 'fork', entry_id: 'e1' } },
      {
        url: '/api/agent/sessions/pi%3As1/branch',
        method: 'POST',
        body: { mode: 'switch', entry_id: 'e1', expected_leaf: 'e2', revision: 2 },
      },
    ])
  })

  it('classifies 409 conflicts across plugin, branch, turn_active, legacy, and checkpoint hash', () => {
    assert.equal(isPluginConflictError(new ApiError('conflict', 409)), true)
    assert.equal(isBranchConflictError(new ApiError('branch_conflict', 409, 'branch_conflict')), true)
    assert.equal(isTurnActiveError(new ApiError('turn active', 409, 'turn_active')), true)
    assert.equal(isLegacyReadonlyError(new ApiError('legacy', 409, 'legacy_session_readonly')), true)
    assert.equal(isHashConflictError(new ApiError('hash mismatch', 409, 'hash_conflict')), true)
    assert.equal(isHashConflictError(new ApiError('not found', 404)), false)
  })

  it('lists, creates, diffs, and restores workspace checkpoints', async () => {
    const reqs = installFetchStub((url, init) => {
      if (url.endsWith('/checkpoints') && (init?.method ?? 'GET') === 'GET') {
        return Response.json({
          msg: 'ok',
          data: [{ checkpoint_id: 'cp-1', session_id: 's1', partial: true, manifest: [], skipped: [], total_bytes: 512, created_at: '2026-12-23T08:00:00Z' }],
        })
      }
      if (url.endsWith('/checkpoints')) {
        return Response.json({
          msg: 'ok',
          data: { checkpoint_id: 'cp-2', session_id: 's1', partial: false, manifest: [], skipped: [], total_bytes: 0, created_at: '2026-12-23T08:01:00Z' },
        })
      }
      if (url.endsWith('/diff')) {
        return Response.json({
          msg: 'ok',
          data: { checkpoint_id: 'cp-1', files: [{ path: 'app.yaml', action: 'modify', diff: '-a\n+b' }] },
        })
      }
      return Response.json({
        msg: 'ok',
        data: { checkpoint_id: 'cp-1', restored_paths: ['app.yaml'], external_ops_not_rolled_back: true },
      })
    })

    const list = await listSessionCheckpoints('s1')
    assert.equal(list.items.length, 1)
    assert.equal(list.items[0].partial, true)
    const created = await createSessionCheckpoint('s1', { label: 'manual' })
    assert.equal(created.checkpoint_id, 'cp-2')
    const diff = await diffSessionCheckpoint('s1', 'cp-1')
    assert.equal(diff.files[0].path, 'app.yaml')
    const restored = await restoreSessionCheckpoint('s1', 'cp-1', {
      confirm: true,
      expected_hashes: { 'app.yaml': 'abc' },
    })
    assert.equal(restored.external_ops_not_rolled_back, true)

    assert.equal(reqs.length, 4)
    assert.equal(reqs[3].url, '/api/agent/sessions/s1/checkpoints/cp-1/restore')
  })

  it('lists, creates, and cancels bounded watches and maps P3 slash commands', async () => {
    const reqs = installFetchStub((url, init) => {
      if (url.endsWith('/watches') && (init?.method ?? 'GET') === 'GET') {
        return Response.json({ msg: 'ok', data: { items: [{ watch_id: 'w-1', status: 'active' }] } })
      }
      if (url.endsWith('/watches')) {
        return Response.json({ msg: 'ok', data: { watch_id: 'w-2', status: 'active' } })
      }
      return Response.json({ msg: 'ok', data: { watch_id: 'w-1', status: 'cancelled' } })
    })

    const watches = await listSessionWatches('s1')
    assert.equal(watches[0].watch_id, 'w-1')
    await createSessionWatch('s1', { prompt: 'watch pods', interval_sec: 120, max_rounds: 5 })
    const cancelled = await cancelSessionWatch('s1', 'w-1')
    assert.equal(cancelled.status, 'cancelled')
    assert.equal(reqs[2].url, '/api/agent/sessions/s1/watches/w-1/cancel')

    assert.equal(isP3DrawerSlashCommand('/tree'), 'tree')
    assert.equal(isP3DrawerSlashCommand('checkpoint'), 'checkpoint')
    assert.equal(isP3DrawerSlashCommand('/rewind'), 'checkpoint')
    assert.equal(isP3DrawerSlashCommand('/watch'), 'watch')
    assert.equal(isP3DrawerSlashCommand('/tools'), null)
    assert.equal(formatBytesCompact(2048), '2.0 KiB')
  })

  it('normalizes Go P3 fork session.id, checkpoint skipped strings, diff sha256/redacted, and pre_restore_checkpoint', () => {
    assert.equal(resolveForkedSessionId({ mode: 'fork', session: { id: 'pi:go-fork' } }), 'pi:go-fork')
    assert.equal(resolveForkedSessionId({ mode: 'fork', new_session_id: 'pi:new', session: { id: 'pi:old' } }), 'pi:new')
    assert.deepEqual(formatSkippedItem('node_modules/'), { path: 'node_modules/', key: 'node_modules/' })
    assert.deepEqual(formatSkippedItem({ path: 'a.bin', reason: 'too large' }), {
      path: 'a.bin',
      reason: 'too large',
      key: 'a.bin:too large',
    })
    assert.equal(
      resolveProtectionCheckpointId({
        checkpoint_id: 'cp-1',
        restored_paths: [],
        pre_restore_checkpoint: { checkpoint_id: 'cp-pre-1' },
        external_ops_not_rolled_back: true,
      }),
      'cp-pre-1',
    )
    assert.deepEqual(
      resolveExpectedHashes({
        checkpoint_id: 'cp-1',
        files: [{ path: 'a.yaml', status: 'modify', sha256: 'sha-from-go', diff: '-1\n+2', redacted: true }],
      }),
      { 'a.yaml': 'sha-from-go' },
    )
  })
})
