import test from 'node:test'
import assert from 'node:assert/strict'
import { ESLint } from 'eslint'

// DESIGN.md §4.2：N7 / #7 / #4-#6 / #8 的 ESLint 反例。
// 原样搬自 legacyAntdContract.test.ts（只改文件名，用例名与正文不变），R5 删除该文件前先落在这里。

const webRoot = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')

test('N7 counter-example: components/ui/** rejects fixed scales, accepts token forms', async () => {
  const eslint = new ESLint({ cwd: webRoot })
  const lint = async (cls: string) =>
    (await eslint.lintText(`export const c = '${cls}'\n`, { filePath: `${webRoot}src/components/ui/__probe__.ts` }))[0].messages.filter(
      (m) => m.ruleId === 'no-restricted-syntax',
    )
  for (const bad of ['h-8 px-2', 'text-sm', 'sm:text-lg font-medium', 'rounded-md', 'flex rounded-xl']) {
    assert.ok((await lint(bad)).length > 0, `"${bad}" must be rejected in components/ui/**`)
  }
  for (const good of ['h-[var(--cds-h-control)]', 'text-body rounded-cds', 'size-[var(--cds-h-control--sm)] px-3.5']) {
    assert.equal((await lint(good)).length, 0, `"${good}" must be accepted`)
  }
  // 只对 components/ui/** 生效
  const [other] = await eslint.lintText("export const c = 'h-8 text-sm'\n", { filePath: `${webRoot}src/views/__probe__.ts` })
  assert.ok(!other.messages.some((m) => m.ruleId === 'no-restricted-syntax' && /N7/.test(m.message)))
})

test('#7 counter-example: size="icon" buttons need aria-label, both self-closing and with children', async () => {
  const eslint = new ESLint({ cwd: webRoot })
  const lint = async (code: string) =>
    (await eslint.lintText(code, { filePath: `${webRoot}src/components/ui/__probe__.tsx` }))[0].messages.filter((m) => m.ruleId === 'no-restricted-syntax' && /aria-label/.test(m.message))
  assert.ok((await lint('export const a = <Button size="icon"><X /></Button>\n')).length > 0, 'children form without aria-label must be rejected')
  assert.ok((await lint('export const a = <CdsButton size="icon" icon={<X />} />\n')).length > 0, 'self-closing form without aria-label must be rejected')
  assert.equal((await lint('export const a = <Button size="icon" aria-label="关闭"><X /></Button>\n')).length, 0, 'aria-label present must pass')
  assert.equal((await lint('export const a = <Button size="sm">保存</Button>\n')).length, 0, 'text buttons are not affected')
  assert.equal((await lint('export const a = <Button size="icon" {...rest}><X /></Button>\n')).length, 0, 'spread props may carry aria-label')
})

test('#4/#5/#6 counter-examples: Tailwind className checks (heavy weights, half-pixel font sizes, surface bg + hex text)', async () => {
  const eslint = new ESLint({ cwd: webRoot })
  const lint = async (code: string) =>
    (await eslint.lintText(code, { filePath: `${webRoot}src/views/__probe__.tsx` }))[0].messages.filter((m) => m.ruleId === 'no-restricted-syntax')
  for (const bad of [
    'export const a = <div className="font-bold" />\n',
    'export const a = <div className="flex font-extrabold" />\n',
    'export const a = <div className={`p-1 font-black`} />\n',
    'export const a = <div className={cn("p-1", cond && "md:font-[700]")} />\n',
    'export const a = <div className="text-[11.5px]" />\n',
    'export const a = <div className="bg-[var(--cds-surface-2)] text-[#ff0000]" />\n',
  ]) {
    assert.ok((await lint(bad)).length > 0, `must be rejected: ${bad.trim()}`)
  }
  for (const ok of [
    'export const a = <div className="font-semibold text-[12px]" />\n',
    'export const a = <div className="font-display-strong text-hero" />\n',
    'export const a = <h1 style={{ fontWeight: "var(--cds-wght-display-strong)" }} />\n',
    'export const a = <div className="bg-[var(--cds-surface-2)] text-foreground" />\n',
    'export const a = <div className="text-[#ff0000]" />\n',
    'export const a = <div title="font-bold is banned" />\n',
  ]) {
    assert.equal((await lint(ok)).length, 0, `must be accepted: ${ok.trim()}`)
  }
})

test('#8 widened (A4): inside <ReadonlyDisabled>, disabled={expr} must end with `|| undefined`', async () => {
  const eslint = new ESLint({ cwd: webRoot })
  const lint = async (code: string) =>
    (await eslint.lintText(code, { filePath: `${webRoot}src/views/__probe__.tsx` }))[0].messages.filter((m) => m.ruleId === 'no-restricted-syntax' && /ReadonlyDisabled/.test(m.message))
  const wrap = (inner: string) => `export const a = <ReadonlyDisabled>${inner}</ReadonlyDisabled>\n`
  for (const bad of [
    '<Switch disabled={busy} />',
    '<Input disabled={!a || !b} />',
    '<Select disabled={cond ? 1 : 0} />',
    '<div><Button disabled={loading} /></div>',
    // R2.7：成员表达式组件（antd 的 Radio.Group / Form.Item / Input.Search 等）同样适用
    '<Radio.Group disabled={busy} />',
    '<Form.Item disabled={!a || !b} />',
    '<Input.Search disabled={busy} />',
    '<Typography.Text.Foo disabled={busy} />',
  ]) assert.ok((await lint(wrap(bad))).length > 0, `must be rejected: ${bad}`)
  for (const ok of [
    '<Switch disabled={busy || undefined} />',
    '<Input disabled={!a || !b || undefined} />',
    '<Input disabled />',
    '<Input disabled={true} />',
    '<input disabled={busy} />',
    '<Radio.Group disabled={busy || undefined} />',
    '<Input.Search disabled />',
    '<motion.div disabled={busy} />',
  ]) assert.equal((await lint(wrap(ok))).length, 0, `must be accepted: ${ok}`)
  // 已知限制（DESIGN §4.2 #8）：展开写法与别名导入 lint 看不到
  assert.equal((await lint(wrap('<Input {...{ disabled: busy }} />'))).length, 0, 'spread is a documented limit')
  assert.equal((await lint('import { ReadonlyDisabled as RD } from "x"\nexport const a = <RD><Input disabled={busy} /></RD>\n')).length, 0, 'aliased import is a documented limit')
  // 子树之外不受影响
  assert.equal((await lint('export const a = <div><Switch disabled={busy} /></div>\n')).length, 0)
})

test('clipboard guard: navigator.clipboard.writeText banned outside src/lib/clipboard.ts', async () => {
  const eslint = new ESLint({ cwd: webRoot })
  const code = 'export async function copy(t: string) { await navigator.clipboard.writeText(t) }\n'
  const [bad] = await eslint.lintText(code, { filePath: `${webRoot}src/views/__probe__.ts` })
  assert.ok(bad.messages.some((m) => m.ruleId === 'no-restricted-syntax' && /clipboard\.writeText/.test(m.message)))
  const [allowed] = await eslint.lintText(code, { filePath: `${webRoot}src/lib/clipboard.ts` })
  assert.ok(!allowed.messages.some((m) => m.ruleId === 'no-restricted-syntax' && /clipboard\.writeText/.test(m.message)))
})

test('N7 + rounded-[var(--radius-*)]: features/zhiwei/ui/** enforced for N7 and repo-wide for fixed radius vars', async () => {
  const eslint = new ESLint({ cwd: webRoot })
  const [zwBad] = await eslint.lintText('export const a = <div className="h-1.5 rounded-[var(--radius-md)]" />\n', {
    filePath: `${webRoot}src/features/zhiwei/ui/__probe__.tsx`,
  })
  assert.ok(zwBad.messages.some((m) => m.ruleId === 'no-restricted-syntax' && /N7/.test(m.message)))
  const [radiusBad] = await eslint.lintText('export const a = <div className="rounded-[var(--radius-md)]" />\n', {
    filePath: `${webRoot}src/views/__probe__.tsx`,
  })
  assert.ok(radiusBad.messages.some((m) => m.ruleId === 'no-restricted-syntax' && /rounded-cds/.test(m.message)))
})
