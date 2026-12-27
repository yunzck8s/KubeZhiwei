import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { envelopeError } from '../src/api/envelope.ts'

describe('envelopeError', () => {
  it('returns {code, msg} for a numeric code >= 400 that includes msg', () => {
    assert.deepEqual(envelopeError({ code: 500, msg: '连接失败', data: null }), {
      code: 500,
      msg: '连接失败',
    })
  })

  it('returns null for a success envelope', () => {
    assert.equal(envelopeError({ code: 200, msg: 'ok', data: { availability: 1 } }), null)
  })

  it('returns null when data is null and there is no code', () => {
    assert.equal(envelopeError({ msg: 'ok', data: null }), null)
  })

  it('returns null for a Status object without msg', () => {
    assert.equal(envelopeError({ kind: 'Status', code: 404 }), null)
  })

  it('returns null when code is a string', () => {
    assert.equal(envelopeError({ code: 'bff_error', msg: '失败' }), null)
  })

  it('returns null for an array or a string body', () => {
    assert.equal(envelopeError([{ code: 500, msg: 'x' }]), null)
    assert.equal(envelopeError('{"code":500,"msg":"x"}'), null)
  })
})
