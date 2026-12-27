// R4-P0g：各交接 §5 里属于 ui/** 的现有组件缺陷（chip 标题、PasswordInput 重复眼睛）
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, mount, q } from './harness.tsx'
import { Combobox } from '../../src/components/ui/combobox.tsx'
import { PasswordInput } from '../../src/components/ui/input.tsx'

afterEach(() => cleanupDom())

test('P0g-chip: multi Combobox chip carries a title, so a label cut off at 12em can be read in full', async () => {
  const long = '备注名 (https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxxxxxxx)'
  const m = await mount(<Combobox multiple aria-label="企微群" options={[{ value: 'a', label: long }]} defaultValue={['a']} />)
  try {
    const span = q('[data-slot="combobox-chip"] span') as HTMLElement
    assert.equal(span.textContent, long)
    assert.equal(span.getAttribute('title'), long)
  } finally {
    m.unmount()
  }
})

test('P0g-pw: PasswordInput hides the browser own reveal button (::-ms-reveal), the custom eye is the only one', async () => {
  const m = await mount(<PasswordInput aria-label="密钥" defaultValue="s3cret" />)
  try {
    const input = q('input') as HTMLInputElement
    assert.equal(input.type, 'password')
    assert.ok(input.className.includes('[&::-ms-reveal]:hidden'), 'native reveal is hidden by class')
    assert.equal(document.querySelectorAll('button[aria-label="显示密码"]').length, 1)
  } finally {
    m.unmount()
  }
})
