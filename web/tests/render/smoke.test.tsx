import test from 'node:test'
import assert from 'node:assert/strict'
import { mount, q, flush } from './harness.tsx'
import { Button } from '../../src/components/ui/button.tsx'
import { ReadonlyContext } from '../../src/components/ui/readonly-context.ts'

test('render smoke: Button mounts, and ReadonlyContext disables it unless ignoreReadonly', async () => {
  const m = await mount(
    <ReadonlyContext.Provider value>
      <Button data-testid="w">保存</Button>
      <Button data-testid="c" ignoreReadonly>取消</Button>
    </ReadonlyContext.Provider>,
  )
  await flush()
  assert.equal(q('[data-testid="w"]')?.hasAttribute('disabled') || q('[data-testid="w"]')?.getAttribute('aria-disabled') === 'true', true)
  assert.equal(q('[data-testid="c"]')?.hasAttribute('disabled'), false)
  m.unmount()
})
