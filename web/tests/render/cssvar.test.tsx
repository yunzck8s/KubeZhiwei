import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, flush, mount } from './harness.tsx'
import { useCssVar } from '../../src/hooks/useCssVar.ts'
import { readCssVar } from '../../src/lib/cssVar.ts'

afterEach(() => cleanupDom())

function Probe() {
  const v = useCssVar('--cds-test-color', 'fallback')
  return <span data-testid="v">{v}</span>
}

test('readCssVar reads a custom property and falls back when it is unset', () => {
  document.documentElement.style.setProperty('--cds-test-color', ' #123456 ')
  assert.equal(readCssVar('--cds-test-color'), '#123456')
  assert.equal(readCssVar('cds-test-color'), '#123456', 'leading -- is optional')
  document.documentElement.style.removeProperty('--cds-test-color')
  assert.equal(readCssVar('--cds-test-color', undefined, 'none'), 'none')
})

test('useCssVar re-reads when <html data-mode / data-accent> changes', async () => {
  document.documentElement.style.setProperty('--cds-test-color', 'red')
  const m = await mount(<Probe />)
  await flush()
  assert.equal(m.container.textContent, 'red')
  await act(async () => {
    document.documentElement.style.setProperty('--cds-test-color', 'blue')
    document.documentElement.setAttribute('data-mode', 'dark')
  })
  await flush(20)
  assert.equal(m.container.textContent, 'blue', 'hook must follow the token value after a theme attribute change')
  document.documentElement.style.removeProperty('--cds-test-color')
  document.documentElement.removeAttribute('data-mode')
  m.unmount()
})
