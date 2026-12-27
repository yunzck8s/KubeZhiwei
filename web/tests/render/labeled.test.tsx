import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, flush, mount } from './harness.tsx'
import { Input } from '../../src/components/ui/input.tsx'
import { Labeled } from '../../src/views/workload-config/SharedPrimitives.tsx'

afterEach(() => cleanupDom())

// R4-WL-C S4：Labeled 用 cloneElement 给子控件注入 aria-labelledby，必须真的落到可聚焦的 <input> 上，
// 且子控件自带 aria-label 时不被覆盖。无 testing-library，按 aria-labelledby 指向的文本手算可访问名称。
function accessibleName(el: Element): string {
  const ids = el.getAttribute('aria-labelledby')
  if (ids) {
    return ids
      .split(/\s+/)
      .map((id) => document.getElementById(id)?.textContent ?? '')
      .join(' ')
      .trim()
  }
  return el.getAttribute('aria-label') ?? ''
}

test('S4 Labeled: label text becomes the accessible name of the wrapped Input', async () => {
  await mount(
    <Labeled label="镜像拉取密钥">
      <Input defaultValue="x" />
    </Labeled>,
  )
  await flush()
  const input = document.querySelector('input') as HTMLInputElement
  assert.ok(input, 'input rendered')
  assert.equal(accessibleName(input), '镜像拉取密钥')
})

test('S4 Labeled: a child that brings its own aria-label is not overridden', async () => {
  await mount(
    <Labeled label="外层标签">
      <Input aria-label="自带名称" defaultValue="x" />
    </Labeled>,
  )
  await flush()
  const input = document.querySelector('input') as HTMLInputElement
  assert.ok(input, 'input rendered')
  assert.equal(input.getAttribute('aria-labelledby'), null)
  assert.equal(accessibleName(input), '自带名称')
})
