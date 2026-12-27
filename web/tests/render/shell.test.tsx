import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { cleanupDom, flush, mount, q } from './harness.tsx'
import { ErrorBoundary } from '../../src/components/ErrorBoundary.tsx'

afterEach(() => cleanupDom())

function Boom(): never {
  throw new Error('渲染炸了：测试用异常')
}

// ErrorBoundary 在 main.tsx 里位于所有 Provider 之外（ErrorBoundary > MotionConfig > AuthProvider > AppProvider > ThemedRoot）。
// 这里不包任何 Provider（没有 TooltipProvider / Toaster / AppProvider / AuthProvider / Router），
// 子组件抛错后兜底页必须照样渲染。
test('ErrorBoundary renders its fallback with no Provider above it', async () => {
  const origError = console.error
  console.error = () => {} // React 与 ErrorBoundary 自己都会 console.error，避免污染测试输出
  try {
    const m = await mount(
      <ErrorBoundary>
        <Boom />
      </ErrorBoundary>,
    )
    await flush()
    const root = q('[data-cds="ErrorBoundary"]')
    assert.ok(root, 'fallback root rendered')
    const text = root.textContent ?? ''
    assert.match(text, /页面出错了/)
    assert.match(text, /渲染炸了：测试用异常/, 'error message is shown')
    const btn = root.querySelector('button')
    assert.ok(btn && /刷新页面/.test(btn.textContent ?? ''), 'reload button rendered')
    assert.equal(btn.hasAttribute('disabled'), false, 'reload button is enabled')
    m.unmount()
  } finally {
    console.error = origError
  }
})

test('ErrorBoundary passes children through when nothing throws', async () => {
  const m = await mount(
    <ErrorBoundary>
      <div data-testid="ok">正常内容</div>
    </ErrorBoundary>,
  )
  await flush()
  assert.equal(q('[data-testid="ok"]')?.textContent, '正常内容')
  assert.equal(q('[data-cds="ErrorBoundary"]'), null)
  m.unmount()
})

// 兜底页不能依赖会在它外面才挂载的东西：antd、theme.ts、任何 Context、Tooltip / toast。
test('ErrorBoundary.tsx imports only React, lucide and CdsButton', () => {
  const src = readFileSync(new URL('../../src/components/ErrorBoundary.tsx', import.meta.url), 'utf8')
  const specs = [...new Set([...src.matchAll(/^import[^'"]*['"]([^'"]+)['"]/gm)].map((m) => m[1]))]
  assert.deepEqual(
    specs.toSorted(),
    ['./cds/CdsButton', 'lucide-react', 'react'],
    `unexpected imports in ErrorBoundary.tsx: ${specs.join(', ')}`,
  )
  const code = src.replace(/\/\*[\s\S]*?\*\//g, '').replace(/^\s*\/\/.*$/gm, '')
  assert.doesNotMatch(code, /\buse(App|Auth|Message|Context)\b/)
})

// 传递依赖（审查 J-16）：上面只钉住 ErrorBoundary.tsx 自己的 import，CdsButton 以后若引入需要 Provider 的东西（Tooltip、Toast、Context），
// 兜底页会在 Provider 之外崩掉而测试不会红。把 ErrorBoundary 的整条本地依赖链（CdsButton → readonly-context）也钉住。
test('ErrorBoundary transitive imports stay Provider-free: CdsButton and readonly-context import only React and each other', () => {
  const importsOf = (rel: string) => {
    const src = readFileSync(new URL(rel, import.meta.url), 'utf8')
    return [...new Set([...src.matchAll(/^(?:import|export)[^'"]*?from\s*['"]([^'"]+)['"]/gm)].map((m) => m[1]))].toSorted()
  }
  assert.deepEqual(importsOf('../../src/components/cds/CdsButton.tsx'), ['../ui/button-variants', '../ui/readonly-context', 'react'])
  assert.deepEqual(importsOf('../../src/components/ui/button-variants.ts'), ['class-variance-authority'])
  assert.deepEqual(importsOf('../../src/components/ui/readonly-context.ts'), ['react'])
})
