import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, click, flush, mount, qa } from './harness.tsx'
import { ReadonlyContext } from '../../src/components/ui/readonly-context.ts'
import { LabelEditorSection, TaintEditorSection } from '../../src/components/NodeLabelTaintEditor.tsx'
import type { NodeDetail } from '../../src/api/types.ts'

afterEach(() => cleanupDom())

// R4-WL-N：节点标签 / 污点编辑器里的快捷预设芯片是写入口，但 Badge 不读 ReadonlyContext，
// 必须在只读上下文（节点详情「标签与污点」页签包在 ReadonlyDisabled 里）里不可点；可写时点一下新增一行。
const node = { metadata: { name: 'n1', labels: { env: 'prod' } }, spec: { taints: [] } } as unknown as NodeDetail
const chip = (text: string) => qa('[data-slot=badge]').find((b) => b.textContent?.startsWith(text)) as HTMLElement | undefined

for (const readonly of [true, false]) {
  const tag = readonly ? '只读' : '可写'
  const wrap = (ui: React.ReactElement) => (readonly ? <ReadonlyContext.Provider value>{ui}</ReadonlyContext.Provider> : ui)

  test(`标签预设芯片（${tag}）`, async () => {
    const calls: unknown[] = []
    await mount(wrap(<LabelEditorSection node={node} rows={[]} onChange={(r) => calls.push(r)} />))
    await flush()
    const c = chip('+ 角色: ingress')
    assert.ok(c, 'preset chip rendered')
    assert.equal(c.getAttribute('role') === 'button', !readonly)
    await click(c)
    assert.equal(calls.length, readonly ? 0 : 1)
  })

  test(`污点预设芯片（${tag}）`, async () => {
    const calls: unknown[] = []
    await mount(wrap(<TaintEditorSection node={node} rows={[]} onChange={(r) => calls.push(r)} />))
    await flush()
    const c = chip('+ 维护驱逐')
    assert.ok(c, 'preset chip rendered')
    assert.equal(c.getAttribute('role') === 'button', !readonly)
    await click(c)
    assert.equal(calls.length, readonly ? 0 : 1)
  })

  test(`标签行输入与移除钮（${tag}）`, async () => {
    await mount(wrap(<LabelEditorSection node={node} rows={[{ k: 'env', v: 'prod' }]} onChange={() => {}} />))
    await flush()
    const inputs = qa('input') as HTMLInputElement[]
    assert.equal(inputs.length, 2)
    assert.equal(inputs.every((i) => i.disabled), readonly)
    const rm = qa('button[aria-label^="移除第"]') as HTMLButtonElement[]
    assert.equal(rm.length, 1)
    assert.equal(rm[0].disabled, readonly)
  })
}
