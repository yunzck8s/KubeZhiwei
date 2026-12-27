import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { resolve } from 'node:path'

import { evaluatePreEdit, runPostEdit } from '../claude-hook.mjs'

describe('claude-hook', () => {
  it('blocks config.yaml and .env* edits regardless of path separator or case', () => {
    for (const target of [
      'config.yaml',
      'D:\\projects\\kubea\\CONFIG.YAML',
      '/app/config.yaml',
      '.env',
      'web/.env.production',
      'D:\\repo\\.ENV.local',
    ]) {
      const res = evaluatePreEdit(JSON.stringify({ tool_input: { file_path: target } }))
      assert.equal(res.code, 2, `Expected block for ${target}`)
      assert.ok(res.stderr.length > 0)
    }
  })

  it('fails closed on empty or invalid JSON payloads', () => {
    for (const badInput of ['', '   ', '{bad json', '[]', 'null', '"str"']) {
      const res = evaluatePreEdit(badInput)
      assert.equal(res.code, 2, `Expected fail-closed exit 2 for ${JSON.stringify(badInput)}`)
      assert.match(res.stderr, /Fail-closed/)
    }
  })

  it('allows normal source files and payloads without file_path', () => {
    for (const okInput of [
      JSON.stringify({ tool_input: { file_path: 'config/config.go' } }),
      JSON.stringify({ tool_input: { file_path: 'D:\\projects\\kubea\\service\\ha_leader.go' } }),
      JSON.stringify({ tool_input: { file_path: 'config-dump.yaml' } }),
      JSON.stringify({ tool_input: {} }),
    ]) {
      const res = evaluatePreEdit(okInput)
      assert.equal(res.code, 0, `Expected allow for ${okInput}`)
      assert.equal(res.stderr, '')
    }
  })

  it('runs gofmt and go vet for existing .go files in post-edit mode without throwing', () => {
    const calls = []
    const res = runPostEdit(
      JSON.stringify({ tool_input: { file_path: 'service/ha_leader.go' } }),
      {
        fileExists: () => true,
        exec: (cmd, args, opts) => {
          calls.push({ cmd, args, cwd: opts?.cwd })
          return ''
        },
      },
    )
    assert.equal(res.code, 0)
    assert.equal(calls.length, 2)
    assert.equal(calls[0].cmd, 'gofmt')
    assert.equal(calls[1].cmd, 'go')
    assert.equal(calls[1].cwd, 'service')
  })

  it('supports CLI execution for pre-edit and post-edit', () => {
    const scriptPath = resolve(import.meta.dirname, '..', 'claude-hook.mjs')
    const blocked = spawnSync(process.execPath, [scriptPath, 'pre-edit'], {
      input: JSON.stringify({ tool_input: { file_path: 'config.yaml' } }),
      encoding: 'utf8',
    })
    assert.equal(blocked.status, 2)

    const postNonGo = spawnSync(process.execPath, [scriptPath, 'post-edit'], {
      input: JSON.stringify({ tool_input: { file_path: 'README.md' } }),
      encoding: 'utf8',
    })
    assert.equal(postNonGo.status, 0)
  })
})
