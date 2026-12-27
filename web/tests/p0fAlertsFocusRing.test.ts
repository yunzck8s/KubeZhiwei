// R4-P0f G：global.css 不再用 `.cds-alerts-workbench button { box-shadow: none !important }` 吃掉告警页按钮的焦点环。
import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const root = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const read = (p: string) => readFileSync(`${root}/${p}`, 'utf8')

test('P0f-G: global.css has no `.cds-alerts-workbench button` rule (it removed the keyboard focus ring)', () => {
  const css = read('src/styles/global.css')
  assert.doesNotMatch(css, /\.cds-alerts-workbench\s+button\b/)
})
