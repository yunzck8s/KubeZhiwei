import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import {
  checkScopedToolDecision,
  filterMcpAllowedTools,
  type ExecutionScope,
} from '../src/chatScope.ts'

interface AuthzMatrixCase {
  name: string
  scope: ExecutionScope
  tool: string
  expected_allow: boolean
}

interface AuthzMatrixFixture {
  version: number
  cases: AuthzMatrixCase[]
}

const repoRoot = resolve(import.meta.dirname, '..', '..')
const fixturePath = join(repoRoot, 'testdata', 'agent_authz_matrix.json')

test('shared Go<->Sidecar agent_authz_matrix.json parity', () => {
  const fixture = JSON.parse(readFileSync(fixturePath, 'utf8')) as AuthzMatrixFixture
  assert.ok(fixture.cases.length > 0, 'matrix must contain cases')

  for (const tc of fixture.cases) {
    const prefixed = tc.tool.startsWith('mcp__kubea__') ? tc.tool : `mcp__kubea__${tc.tool}`
    const decision = checkScopedToolDecision(prefixed, tc.scope)
    const allowedByDecision = !decision.denyReason
    assert.equal(
      allowedByDecision,
      tc.expected_allow,
      `[${tc.name}] checkScopedToolDecision(${prefixed}) got allow=${allowedByDecision} (denyReason=${decision.denyReason ?? 'none'}), want ${tc.expected_allow}`,
    )

    const filtered = filterMcpAllowedTools([prefixed], tc.scope)
    const allowedByFilter = filtered.includes(prefixed)
    assert.equal(
      allowedByFilter,
      tc.expected_allow,
      `[${tc.name}] filterMcpAllowedTools([${prefixed}]) got allow=${allowedByFilter}, want ${tc.expected_allow}`,
    )
  }
})
