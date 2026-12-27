// RV-2 S5：「自由输入 + 候选」原语 components/ui/auto-complete，以及迁到它上面的三处（SLA 域名框、流量分析 SuggestInput、日志去重字段框）。
// 各处迁移前的提交时机（回车、失焦、清空、组词中的回车）逐条钉住。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { act, cleanupDom, click, flush, key, mount, q, qa } from './harness.tsx'
import { AutoComplete } from '../../src/components/ui/auto-complete.tsx'
import { ReadonlyContext } from '../../src/components/ui/readonly-context.ts'
import { SlaDomainInput } from '../../src/views/sla/SlaDomainInput.tsx'
import { SuggestInput } from '../../src/views/nginx-analytics/SuggestInput.tsx'

afterEach(() => cleanupDom())

function typeInto(el: HTMLInputElement, text: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  setter.call(el, text)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}
const input = () => q('input[data-slot="input-group-control"]') as HTMLInputElement

function SuggestHarness({ log, committed = '', options = ['/api/a', '/api/b'] }: { log: string[]; committed?: string; options?: string[] }) {
  const [draft, setDraft] = useState('')
  return (
    <SuggestInput
      draft={draft}
      committed={committed}
      options={options}
      placeholder="接口路径"
      ariaLabel="接口路径"
      onDraft={(v) => {
        log.push(`draft:${v}`)
        setDraft(v)
      }}
      onCommit={(v, picked) => log.push(`commit:${v}:${picked}`)}
    />
  )
}

test('AutoComplete：aria-label、placeholder 透传；候选为空时不渲染弹层', async () => {
  await mount(<AutoComplete items={[]} inputValue="" onInputValueChange={() => {}} inputProps={{ 'aria-label': '字段', placeholder: '输入' }} />)
  assert.equal(input().getAttribute('aria-label'), '字段')
  assert.equal(input().placeholder, '输入')
  assert.equal(qa('[data-slot="combobox-content"]').length, 0)
})

test('AutoComplete：只读上下文下输入框禁用', async () => {
  await mount(
    <ReadonlyContext.Provider value>
      <AutoComplete items={[{ value: 'a' }]} inputValue="" onInputValueChange={() => {}} />
    </ReadonlyContext.Provider>,
  )
  assert.equal(input().disabled, true)
})

test('SlaDomainInput：每敲一个字符回写一次，值不被候选过滤吞掉', async () => {
  const seen: string[] = []
  function H() {
    const [v, setV] = useState('')
    return (
      <SlaDomainInput
        value={v}
        options={['a.example.com']}
        aria-label="域名 1"
        onChange={(x) => {
          seen.push(x)
          setV(x)
        }}
      />
    )
  }
  await mount(<H />)
  await act(async () => typeInto(input(), 'zz'))
  await flush(10)
  assert.deepEqual(seen, ['zz'])
  assert.equal(input().value, 'zz')
})

test('SuggestInput：回车提交 trim 后的输入；组词中的回车（keyCode 229）不提交', async () => {
  const log: string[] = []
  await mount(<SuggestHarness log={log} options={[]} />)
  await act(async () => typeInto(input(), '  /x  '))
  await key(input(), 'Enter', { keyCode: 229 })
  assert.deepEqual(
    log.filter((l) => l.startsWith('commit')),
    [],
    '组词中的回车不提交',
  )
  await key(input(), 'Enter')
  assert.deepEqual(
    log.filter((l) => l.startsWith('commit')),
    ['commit:/x:false'],
  )
})

test('SuggestInput：失焦提交 trim 后的输入；与已提交值相同则不提交', async () => {
  const log: string[] = []
  await mount(<SuggestHarness log={log} committed="/same" options={[]} />)
  await act(async () => typeInto(input(), '/y '))
  await act(async () => input().dispatchEvent(new FocusEvent('focusout', { bubbles: true })))
  await act(async () => input().blur())
  assert.ok(log.includes('commit:/y:false'), `失焦提交，实际 ${JSON.stringify(log)}`)
  log.length = 0
  await act(async () => typeInto(input(), '/same'))
  await act(async () => input().blur())
  assert.ok(!log.some((l) => l.startsWith('commit')), '与已提交值相同不提交')
})

test('SuggestInput：清除钮清空草稿并立即提交空值；只读时没有清除钮', async () => {
  const log: string[] = []
  await mount(<SuggestHarness log={log} committed="/old" options={[]} />)
  await act(async () => typeInto(input(), '/old'))
  log.length = 0
  await click(q('[aria-label="清除"]'))
  assert.deepEqual(log, ['draft:', 'commit::false'])
  cleanupDom()
  await mount(
    <ReadonlyContext.Provider value>
      <SuggestHarness log={[]} options={[]} />
    </ReadonlyContext.Provider>,
  )
  assert.equal(q('[aria-label="清除"]'), null)
  assert.equal(input().disabled, true)
})

test('应改-9 AutoComplete：关闭态 Esc 不清空输入并向外层冒泡、透传 aria-invalid 到 InputGroup、locked 隐藏 endSlot 且选项带 title', async () => {
  let wrapperEscaped = 0
  let userKeyDownCount = 0

  function Demo() {
    const [val, setVal] = useState('existing-value')
    return (
      <div
        onKeyDown={(e) => {
          if (e.key === 'Escape') wrapperEscaped++
        }}
      >
        <AutoComplete
          items={[{ value: 'opt-1', label: 'A Very Long Option Label For Hover Tooltip' }]}
          inputValue={val}
          onInputValueChange={(v) => setVal(v)}
          openOnInputClick
          endSlot={<button type="button" aria-label="清除测试">x</button>}
          inputProps={{
            'aria-label': '命令参数',
            'aria-invalid': true,
            onKeyDown: () => {
              userKeyDownCount++
            },
          }}
        />
      </div>
    )
  }

  await mount(<Demo />)
  const group = q('[data-slot="input-group"]') as HTMLElement
  assert.equal(group.getAttribute('aria-invalid'), 'true', 'InputGroup 转发 aria-invalid')
  assert.ok(q('button[aria-label="清除测试"]'), '非锁定态保留 endSlot')

  assert.equal(input().value, 'existing-value')
  await act(async () => input().focus())
  await key(input(), 'Escape')
  await flush(30)
  assert.equal(input().value, 'existing-value', '关闭态按 Esc 不清空已有输入')
  assert.equal(userKeyDownCount, 1, '保留调用方 onKeyDown 回调')
  assert.equal(wrapperEscaped, 1, '关闭态 Esc 向外层弹窗/容器冒泡')

  await click(input())
  await key(input(), 'ArrowDown')
  await flush(30)
  const itemText = q('[data-slot="combobox-item"] span[title]') as HTMLElement | null
  assert.equal(itemText?.getAttribute('title'), 'A Very Long Option Label For Hover Tooltip')

  cleanupDom()
  await mount(
    <ReadonlyContext.Provider value>
      <AutoComplete
        items={[{ value: 'a' }]}
        inputValue="a"
        onInputValueChange={() => {}}
        endSlot={<button type="button" aria-label="锁定测试按钮">x</button>}
      />
    </ReadonlyContext.Provider>,
  )
  assert.equal(qa('button[aria-label="锁定测试按钮"]').length, 0, '只读锁定态拦截渲染 endSlot')
})
