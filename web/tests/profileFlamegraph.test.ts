import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { CorootProfileFrame } from '../src/api/corootProfiling.ts'
import {
  buildProfileFlameRows,
  computeFrameDiffPercent,
  resolveFlameFrameBackground,
  resolveProfileFocus,
  summarizeFlameSearch,
} from '../src/views/apm/profileFlamegraph.ts'

const leaf = { name: 'write', total: 300, self: 300 }
const root: CorootProfileFrame = {
  name: 'root', total: 1000, self: 99,
  children: [
    { name: 'small', total: 1, self: 1 },
    { name: 'handler', total: 600, self: 300, children: [leaf] },
    { name: 'other', total: 300, self: 300 },
  ],
}

test('profile widths use inclusive weight and reserve self weight and narrow siblings', () => {
  const rows = buildProfileFlameRows(root)
  assert.deepEqual(rows[1].map(({ frame, left, width }) => [frame.name, left, width]), [
    ['handler', 0.1, 60],
    ['other', 60.1, 30],
  ])
  assert.equal(rows[2][0].width, 30)
  assert.deepEqual(rows[2][0].path, ['handler', 'write'])
  assert.deepEqual(buildProfileFlameRows({ name: 'root', total: 0, self: 0 }), [])
})

test('zoom rebases the subtree and falls back to its nearest surviving parent after refresh', () => {
  const focus = resolveProfileFocus(root, ['handler', 'removed'])
  assert.deepEqual(focus.path, ['handler'])
  const rows = buildProfileFlameRows(focus.frame)
  assert.equal(rows[0][0].width, 100)
  assert.equal(rows[1][0].width, 50)
  assert.equal(resolveProfileFocus(root, ['handler', 'write']).frame, leaf)
})

test('diff flamegraph colors regressions in --cds-error and improvements in --cds-success', () => {
  const regressed: CorootProfileFrame = {
    name: 'encoding/json.Marshal',
    total: 500,
    self: 200,
    base: 100,
    comp: 400,
  }
  const improved: CorootProfileFrame = {
    name: 'runtime.mallocgc',
    total: 500,
    self: 150,
    base: 400,
    comp: 100,
  }

  const regDiff = computeFrameDiffPercent(regressed, 1000, 1000)
  assert.equal(regDiff.deltaPct, 30)
  assert.match(
    resolveFlameFrameBackground(regressed, {
      diffMode: true,
      baseRootTotal: 1000,
      compRootTotal: 1000,
    }),
    /--cds-error/,
  )

  const impDiff = computeFrameDiffPercent(improved, 1000, 1000)
  assert.equal(impDiff.deltaPct, -30)
  assert.match(
    resolveFlameFrameBackground(improved, {
      diffMode: true,
      baseRootTotal: 1000,
      compRootTotal: 1000,
    }),
    /--cds-success/,
  )
})

test('flamegraph search computes non-double-counted inclusive share across nested matches', () => {
  const tree: CorootProfileFrame = {
    name: 'root',
    total: 1000,
    self: 0,
    children: [
      {
        name: 'json.encodeState',
        total: 400,
        self: 100,
        children: [{ name: 'json.stringEncoder', total: 300, self: 300 }],
      },
      { name: 'net/http.Read', total: 600, self: 600 },
    ],
  }
  const res = summarizeFlameSearch(tree, 'json')
  assert.equal(res.matchedCount, 2)
  assert.equal(res.matchedWeight, 400)
  assert.equal(res.matchedPct, 40)
})
