import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { paginateClient } from '../src/lib/clientPaging.ts'

describe('paginateClient', () => {
  const items = ['a', 'b', 'c', 'd', 'e']

  it('slices the requested page and reports the full length', () => {
    const page = paginateClient(items, 2, 2)
    assert.deepEqual(page.items, ['c', 'd'])
    assert.equal(page.page, 2)
    assert.equal(page.total, 5)
  })

  it('clamps an out-of-range page back onto the last page, and a non-positive page onto the first', () => {
    const high = paginateClient(items, 9, 2)
    assert.deepEqual(high.items, ['e'])
    assert.equal(high.page, 3)
    assert.equal(high.total, 5)

    const low = paginateClient(items, 0, 2)
    assert.deepEqual(low.items, ['a', 'b'])
    assert.equal(low.page, 1)
  })

  it('returns an empty page for an empty collection', () => {
    const page = paginateClient([], 4, 8)
    assert.deepEqual(page.items, [])
    assert.equal(page.page, 1)
    assert.equal(page.total, 0)
  })
})
