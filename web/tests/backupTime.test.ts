import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { cronLocalHint, localTzLabel } from '../src/lib/backupTime.ts'

describe('backupTime', () => {
  it('converts a single minute and hour into a local hint', () => {
    assert.equal(cronLocalHint('30 2 * * *', 480), 'UTC 02:30 ≈ 本地 10:30')
    assert.equal(cronLocalHint('  00   8  *  *  * ', 0), 'UTC 08:00 ≈ 本地 08:00')
    assert.equal(cronLocalHint('5 9 * * 1', 60), 'UTC 09:05 ≈ 本地 10:05')
    // 日字段不是单一整数时，分和时仍然可以换算
    assert.equal(cronLocalHint('30 2 */2 * *', 480), 'UTC 02:30 ≈ 本地 10:30')
  })

  it('wraps the local clock across midnight in both directions', () => {
    assert.equal(cronLocalHint('30 22 * * *', 480), 'UTC 22:30 ≈ 本地 06:30')
    assert.equal(cronLocalHint('30 2 * * *', -480), 'UTC 02:30 ≈ 本地 18:30')
    assert.equal(cronLocalHint('0 0 * * *', -1), 'UTC 00:00 ≈ 本地 23:59')
    assert.equal(cronLocalHint('30 2 * * *', 1500), 'UTC 02:30 ≈ 本地 03:30')
  })

  it('returns null when minute or hour is not a single integer', () => {
    assert.equal(cronLocalHint('*/5 * * * *', 480), null)
    assert.equal(cronLocalHint('0 */5 * * *', 480), null)
    assert.equal(cronLocalHint('0,30 2 * * *', 480), null)
    assert.equal(cronLocalHint('0-15 2 * * *', 480), null)
    assert.equal(cronLocalHint('*/5', 480), null)
    assert.equal(cronLocalHint('30 2 * *', 480), null)
    assert.equal(cronLocalHint('', 480), null)
  })

  it('localTzLabel formats the runtime offset like UTC+8', () => {
    const original = Date.prototype.getTimezoneOffset
    const withOffset = (reported: number, expected: string) => {
      Date.prototype.getTimezoneOffset = () => reported
      try {
        assert.equal(localTzLabel(), expected)
      } finally {
        Date.prototype.getTimezoneOffset = original
      }
    }
    withOffset(-480, 'UTC+8')
    withOffset(-330, 'UTC+5:30')
    withOffset(0, 'UTC+0')
    withOffset(300, 'UTC-5')
    withOffset(570, 'UTC-9:30')
  })
})
