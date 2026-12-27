import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { fromOpt, toOpt } from '../src/views/ai-settings/sidecarOpt.ts'

describe('SidecarCard toOpt/fromOpt', () => {
  it('「跟随默认」与哨兵值互换，其它值原样通过', () => {
    assert.equal(toOpt(undefined), '__default__')
    assert.equal(toOpt(''), '__default__')
    assert.equal(toOpt('full'), 'full')
    assert.equal(fromOpt('__default__'), undefined)
    assert.equal(fromOpt(null), undefined)
    assert.equal(fromOpt(''), undefined)
    assert.equal(fromOpt('x'), 'x')
  })
})
