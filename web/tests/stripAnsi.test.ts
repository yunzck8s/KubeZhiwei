import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { consumeLogChunk, flushLogPartial, stripAnsi } from '../src/lib/stripAnsi.ts'

// 按 zerolog v1.28 ConsoleWriter（NoColor: false）的格式手写，不是从 Pod 里抓的原始字节：
// 时间戳 ESC[90m、级别 WRN 为 ESC[31m、字段名 ESC[36m、复位 ESC[0m。
const ZEROLOG_WARN =
  '\u001b[90m2026-11-10T02:04:05Z\u001b[0m \u001b[31mWRN\u001b[0m Event discarded as being older then maxEventAgeSeconds \u001b[36mevent age=\u001b[0m5m0.069544883s \u001b[36mevent name=\u001b[0mkubea-server-67b0bddd6d-xkhc \u001b[36mevent namespace=\u001b[0mndefault'

describe('stripAnsi', () => {
  it('strips zerolog ConsoleWriter color codes and keeps the log text', () => {
    assert.equal(
      stripAnsi(ZEROLOG_WARN),
      '2026-11-10T02:04:05Z WRN Event discarded as being older then maxEventAgeSeconds event age=5m0.069544883s event name=kubea-server-67b0bddd6d-xkhc event namespace=ndefault',
    )
  })

  it('strips nested bold+color the way zerolog wraps ERR', () => {
    assert.equal(stripAnsi('\u001b[1m\u001b[31mERR\u001b[0m\u001b[0m boom'), 'ERR boom')
  })

  it('strips CSI erase and OSC window title without touching the message', () => {
    assert.equal(stripAnsi('before\u001b[2K\u001b]0;title\u0007after'), 'beforeafter')
    assert.equal(stripAnsi('a\u001b]0;title\u001b\\b'), 'ab')
  })

  it('does not swallow text sitting between two OSC sequences', () => {
    assert.equal(
      stripAnsi('\u001b]8;;http://x\u001b\\text\u001b]8;;\u001b\\ end'),
      'text end',
    )
    assert.equal(stripAnsi('a\u001b]0;t\u001b\\ keep \u001b]0;u\u0007c'), 'a keep c')
  })

  it('leaves plain text and a literal [36m that has no ESC', () => {
    assert.equal(stripAnsi('event age=5m [36m not a code'), 'event age=5m [36m not a code')
    assert.equal(stripAnsi(''), '')
  })

  it('leaves a sequence cut off before its final byte', () => {
    assert.equal(stripAnsi('tail\u001b[36'), 'tail\u001b[36')
  })
})

describe('consumeLogChunk', () => {
  it('keeps a color sequence split across frames until the line is complete', () => {
    const first = consumeLogChunk('', 'prefix \u001b[3')
    assert.deepEqual(first.lines, [])
    assert.equal(first.partial, 'prefix \u001b[3')

    const second = consumeLogChunk(first.partial, '6mfield=\u001b[0mvalue\nnext \u001b[31mWRN\u001b[0m')
    assert.deepEqual(second.lines, ['prefix field=value'])
    assert.equal(second.partial, 'next \u001b[31mWRN\u001b[0m')
    assert.deepEqual(flushLogPartial(second.partial), ['next WRN'])
  })

  it('keeps a sequence whose frame ends on the ESC byte itself', () => {
    const first = consumeLogChunk('', 'x\u001b')
    assert.deepEqual(first.lines, [])
    assert.equal(first.partial, 'x\u001b')
    const second = consumeLogChunk(first.partial, '[36my\n')
    assert.deepEqual(second.lines, ['xy'])
    assert.equal(second.partial, '')
  })

  it('flush of an empty partial yields no line', () => {
    assert.deepEqual(flushLogPartial(''), [])
  })
})
