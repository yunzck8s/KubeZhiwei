import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { MarketUploadModal } from '../../src/views/market/MarketUploadModal.tsx'

// R4-M-B 审查 Y2 / Y3：
// Y2 应用 ID 的红字取决于包类型 / 运行形态 / 模式，改了这些之后（提交过一次）要自动重验，红字自己消失；
// Y3 文件区的错误要挂到控件上：拖拽区 aria-describedby 指向错误节点，role="button" 上不放 aria-invalid。

afterEach(() => cleanupDom())

const OK_ID_ERR = '独立工具镜像'
const dialog = () => q('[role=dialog]') as HTMLElement
const btn = (label: string) =>
  qa('[role=dialog] button').find((b) => b.textContent?.replace(/\s+/g, '') === label.replace(/\s+/g, '')) as HTMLElement
const alerts = () => qa('[role=dialog] [role=alert]').map((a) => a.textContent ?? '')

async function openModal() {
  await mount(<MarketUploadModal open onClose={() => {}} onUploaded={() => {}} />)
  await flush(30)
  assert.ok(dialog(), '弹窗已打开')
}

async function pickFile(name: string) {
  const input = dialog().querySelector('input[type=file]') as HTMLInputElement
  const f = new File([new Uint8Array(10)], name)
  Object.defineProperty(input, 'files', { value: [f], configurable: true })
  await act(async () => {
    input.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await flush(10)
}

async function choose(triggerLabel: string, optionText: string) {
  const label = qa('[role=dialog] label').find((l) => l.textContent?.includes(triggerLabel)) as HTMLLabelElement
  assert.ok(label, `有「${triggerLabel}」标签`)
  const trigger = document.getElementById(label.htmlFor) as HTMLElement
  assert.ok(trigger, `「${triggerLabel}」有控件`)
  await click(trigger)
  await flush(30)
  const opt = qa('[role=option]').find((o) => o.textContent?.includes(optionText)) as HTMLElement
  assert.ok(opt, `有选项「${optionText}」`)
  await click(opt)
  await flush(30)
}

test('Y2：提交报「应用 ID」错误后，把包类型改成独立工具镜像，红字自己消失', async () => {
  await openModal()
  await pickFile('x.tar')
  await click(btn('开始上传'))
  await flush(30)
  assert.ok(alerts().some((t) => t.includes(OK_ID_ERR)), `提交后应用 ID 下有红字：${JSON.stringify(alerts())}`)

  await choose('包类型', '独立工具镜像')
  assert.ok(!alerts().some((t) => t.includes(OK_ID_ERR)), `改包类型后红字应消失：${JSON.stringify(alerts())}`)
})

test('Y2：切到拆分上传，应用 ID 红字按新模式重算', async () => {
  await openModal()
  await pickFile('x.tar')
  await click(btn('开始上传'))
  await flush(30)
  assert.ok(alerts().some((t) => t.includes(OK_ID_ERR)))

  const split = qa('[role=dialog] [role=tab]').find((r) => r.textContent?.includes('拆分上传')) as HTMLElement
  assert.ok(split, '有拆分上传选项')
  await click(split)
  await flush(30)
  assert.ok(!alerts().some((t) => t.includes(OK_ID_ERR)), `拆分模式没选文件，不应有应用 ID 红字：${JSON.stringify(alerts())}`)
})

test('Y2：空提交留下的文件区错误，切到拆分上传再切回后不残留', async () => {
  await openModal()
  await click(btn('开始上传'))
  await flush(30)
  assert.ok(alerts().some((t) => t.includes('请先选择离线应用包')))

  const tab = (text: string) => qa('[role=dialog] [role=tab]').find((r) => r.textContent?.includes(text)) as HTMLElement
  await click(tab('拆分上传'))
  await flush(30)
  await click(tab('单包上传'))
  await flush(30)
  assert.deepEqual(alerts(), [], '切回单包后没有残留红字')
})

test('Y3：文件区错误挂到拖拽区（aria-describedby），role=button 上没有 aria-invalid', async () => {
  await openModal()
  await click(btn('开始上传'))
  await flush(30)
  const zone = dialog().querySelector('[role=button][aria-label="选择或拖拽离线应用包"]') as HTMLElement
  assert.ok(zone, '有拖拽区')
  const id = zone.getAttribute('aria-describedby')
  assert.ok(id, '拖拽区有 aria-describedby')
  const err = document.getElementById(id)
  assert.ok(err, 'aria-describedby 指向的节点存在')
  assert.equal(err.getAttribute('role'), 'alert')
  assert.match(err.textContent ?? '', /请先选择离线应用包/)
  assert.equal(zone.getAttribute('aria-invalid'), null, 'role=button 不允许 aria-invalid')
})
