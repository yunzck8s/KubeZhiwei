// R4-P0f D 组：Sonner 错误提示的语义色图标。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { toast } from 'sonner'
import { act, cleanupDom, flush, mount, q, qa } from './harness.tsx'
import { Toaster } from '../../src/components/ui/sonner.tsx'

afterEach(() => cleanupDom())

test('P0f-D1: toast.error shows an icon coloured with the error token; a plain toast does not', async () => {
  const m = await mount(<Toaster />)
  await act(async () => {
    toast.error('保存失败')
    toast('普通提示')
  })
  await flush(60)
  const err = q('[data-sonner-toast][data-type="error"]') as HTMLElement
  assert.ok(err, 'error toast rendered')
  const icon = err.querySelector('[data-icon] svg') as SVGElement
  assert.ok(icon, 'error toast has an icon')
  assert.ok(icon.getAttribute('class')?.includes('text-[var(--cds-error)]'), icon.getAttribute('class') ?? '')
  const plain = qa('[data-sonner-toast]').find((t) => t.getAttribute('data-type') !== 'error') as HTMLElement
  assert.ok(plain, 'plain toast rendered')
  assert.ok(!(plain.querySelector('[data-icon] svg')?.getAttribute('class') ?? '').includes('--cds-error'))
  m.unmount()
})
