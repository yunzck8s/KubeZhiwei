import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { sanitizeThinking } from '../src/lib/thinkingSanitize.ts'

describe('sanitizeThinking', () => {
  it('deletes a marker that occupies its own line and keeps the lines around it', () => {
    assert.equal(
      sanitizeThinking('先看日志\n<<TOOL_RESULT>>\n再下结论', { live: false }),
      '先看日志\n\n再下结论',
    )
    assert.equal(
      sanitizeThinking('先看日志\n<</TOOL_RESULT>>\n再下结论', { live: true }),
      '先看日志\n\n再下结论',
    )
  })

  it('deletes an inline marker and keeps the text before and after it', () => {
    assert.equal(
      sanitizeThinking('保留 <<ANSWER>> 后面 <</ANSWER>> 的文字', { live: false }),
      '保留  后面  的文字',
    )
    assert.equal(
      sanitizeThinking('前缀 <<NOTE>> 后缀还在', { live: true }),
      '前缀  后缀还在',
    )
  })

  it('leaves heredoc, spaced angles, and lowercase markers untouched', () => {
    for (const live of [false, true]) {
      assert.equal(sanitizeThinking('cat <<EOF', { live }), 'cat <<EOF')
      assert.equal(sanitizeThinking('a << b >> c', { live }), 'a << b >> c')
      assert.equal(sanitizeThinking('小写 <<foo>> 保留', { live }), '小写 <<foo>> 保留')
    }
  })

  it('hides a trailing partial marker only while the stream is live', () => {
    const partials = [
      '思路 <<',
      '思路 <</',
      '思路 <<CH',
      '思路 <<CHANNEL',
      '思路 <<TOOL_RESULT',
      '思路 <<CHANNEL>',
      '思路 <</CHANNEL',
    ]
    for (const raw of partials) {
      assert.equal(sanitizeThinking(raw, { live: false }), raw)
      assert.equal(sanitizeThinking(raw, { live: true }), '思路')
    }
  })

  it('collapses three or more newlines to two after markers are removed', () => {
    assert.equal(sanitizeThinking('上\n\n<<NOTE>>\n\n下', { live: false }), '上\n\n下')
    assert.equal(sanitizeThinking('a\n\n\nb', { live: true }), 'a\n\nb')
  })
})
