import { it } from 'node:test'
import assert from 'node:assert/strict'
import { resolveCodeFenceDisplay } from '../src/lib/codeFenceDisplay.ts'

it('无语言或纯文本围栏标「文本」，含框线字符时标「示意图」，显式语言保持原样', () => {
  for (const lang of ['', 'text', 'plaintext', 'txt']) {
    assert.deepEqual(resolveCodeFenceDisplay(lang, 'kubectl get pods'), { language: 'plaintext', label: '文本', diagram: false })
    assert.deepEqual(resolveCodeFenceDisplay(lang, '┌──┐\n│ A │\n└─┬┘'), { language: 'plaintext', label: '示意图', diagram: true })
  }
  assert.equal(resolveCodeFenceDisplay('', 'A → B ↓ C').diagram, false, '箭头不算框线')
  assert.deepEqual(
    resolveCodeFenceDisplay('', 'line 1 very long log\n────────\nline 3'),
    { language: 'plaintext', label: '文本', diagram: false },
    '只有一行分隔线的日志仍按文本折行',
  )
  assert.deepEqual(resolveCodeFenceDisplay('bash', '├── a\n└── b'), { language: 'bash', label: 'bash', diagram: false })
  assert.deepEqual(resolveCodeFenceDisplay('a2ui', '{}'), { language: 'json', label: 'json', diagram: false })
})