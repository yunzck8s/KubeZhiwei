import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

// R5-VIS：global.css 的全局字体重置与 body 行高。
// 1) 表单控件的 font-family: inherit 必须在 @layer base 里。不在 layer 里的规则优先级高于 utilities 层，
//    会让 <input className="font-mono"> 退回正文字体（RV-1 Y1：工作负载配置页约 74 个等宽输入框渲染成 Inter）。
// 2) #root 行高 = 原 antd <App> 给应用树设的值 (字号+8)/字号：舒适 21/13，紧凑 20/12（实测 computed 前后一致）。

const css = readFileSync(new URL('../src/styles/global.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

/** 顶层规则（深度 0，不含 @media / @layer 内部）：返回 [选择器, 声明块]。 */
function topLevelRules(src: string): Array<[string, string]> {
  const out: Array<[string, string]> = []
  let depth = 0
  let start = 0
  let selStart = 0
  for (let i = 0; i < src.length; i++) {
    const ch = src[i]
    if (ch === '{') {
      if (depth === 0) { selStart = start; start = i + 1 }
      depth++
    } else if (ch === '}') {
      depth--
      if (depth === 0) { out.push([src.slice(selStart, start - 1).trim(), src.slice(start, i)]); start = i + 1 }
    } else if (ch === ';' && depth === 0) start = i + 1
  }
  return out
}

test('global.css: no unlayered rule sets font-family on bare form controls (it would beat utilities such as font-mono)', () => {
  const offenders = topLevelRules(css).filter(([sel, body]) => {
    if (sel.startsWith('@')) return false
    const bare = sel.split(',').map((s) => s.trim()).some((s) => /^(button|input|select|textarea)$/.test(s))
    return bare && /font-family\s*:/.test(body)
  })
  assert.deepEqual(offenders.map(([s]) => s), [], 'move the control font-family reset into @layer base')
})

test('global.css: the control font-family reset lives in @layer base', () => {
  const base = topLevelRules(css).find(([sel]) => sel === '@layer base')
  assert.ok(base, '@layer base block must exist')
  assert.match(base[1], /button,\s*input,\s*select,\s*textarea\s*\{[^}]*font-family:\s*inherit/)
})

test('global.css: #root line-height keeps the old antd App value, body stays 1.5 for portals', () => {
  const rules = topLevelRules(css)
  const root = rules.find(([sel]) => sel === '#root')
  const compact = rules.find(([sel]) => sel === '[data-density="compact"] #root')
  const body = rules.find(([sel]) => sel === 'body')
  assert.ok(root && compact && body, '#root, compact #root and body rules must exist')
  assert.match(root[1], /line-height:\s*1\.6153846154\s*;/, 'comfortable 13px: (13+8)/13')
  assert.match(compact[1], /line-height:\s*1\.6666666667\s*;/, 'compact 12px: (12+8)/12')
  assert.match(body[1], /line-height:\s*1\.5\s*;/, 'body (and Radix portals under it) keeps 1.5')
})
