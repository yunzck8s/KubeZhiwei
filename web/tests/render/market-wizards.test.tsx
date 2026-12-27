import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MemoryRouter } from 'react-router-dom'
import { act, cleanupDom, click, flush, mount, qa } from './harness.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { MarketDeployWizard } from '../../src/views/market/MarketDeployWizard.tsx'
import { MarketStackWizard } from '../../src/views/market/MarketStackWizard.tsx'

// R4-M-C：部署向导 / Stack 向导的「必填」校验从 message.warning 改成字段下面的红字（文案一字不改），
// 提交前不发请求，随输入重验；字段带 aria-invalid / aria-describedby。

const realFetch = globalThis.fetch
let writes: string[] = []
beforeEach(() => {
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  writes = []
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    if (init?.method && init.method !== 'GET') writes.push(`${init.method} ${url.pathname}`)
    const data =
      url.pathname === '/api/auth/me'
        ? { username: 'admin', is_super_admin: true, permissions: [] }
        : url.pathname === '/api/market/apps/demo/charts/1.0.0'
          ? { chart: { id: 'c1', app_id: 'demo', version: '1.0.0', variant: 'default' }, default_values_yaml: 'a: 1\n', images: [] }
          : url.pathname === '/api/market/clusters/env-hints'
            ? { cluster: 'c1', storage_classes: ['local-path'], default_storage_class: 'local-path', tool_images: [], detected_nacos_servers: [] }
            : { items: [], total: 0 }
    return new Response(JSON.stringify({ msg: 'ok', data }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

function typeInto(el: HTMLInputElement, text: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, text)
  el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: text.slice(-1) }))
}
const dialogBtn = (label: string) => qa('[role=dialog] button').find((b) => b.textContent?.replace(/\s+/g, '').includes(label.replace(/\s+/g, ''))) as HTMLElement
const alerts = () => qa('[role=dialog] [role=alert]').map((a) => a.textContent ?? '')
const inputByPh = (ph: string) => qa('[role=dialog] input').find((i) => (i as HTMLInputElement).placeholder === ph) as HTMLInputElement

const app = { id: 'demo', display_name: 'Demo', slug: 'demo', category: 'middleware', app_type: 'helm', runtime_type: 'k8s' }

async function mountWith(ui: React.ReactElement) {
  const m = await mount(
    <MemoryRouter>
      <AppProvider>
        <AuthProvider>{ui}</AuthProvider>
      </AppProvider>
    </MemoryRouter>,
  )
  await flush(80)
  return m
}

test('部署向导：Release 名称为空点「下一步」，错误落在字段下面、不前进；输入后红字消失再前进', async () => {
  const detail = { app, charts: [{ id: 'c1', app_id: 'demo', version: '1.0.0', variant: 'default', package_format: 'bundle', status: 'active' }], images: [], releases: [] } as never
  await mountWith(<MarketDeployWizard open detail={detail} initialMode="install" initialCluster="c1" initialNamespace="gateway" onClose={() => {}} />)
  await flush(60)

  const rel = inputByPh('如 nginx-proxy')
  assert.ok(rel, '有 Release 名称输入框')
  await act(async () => typeInto(rel, ''))
  await click(dialogBtn('下一步：配置 Values'))
  await flush(30)
  assert.ok(alerts().includes('请填写目标命名空间与 Release 名称'), `字段下面有红字：${JSON.stringify(alerts())}`)
  assert.equal(rel.getAttribute('aria-invalid'), 'true')
  assert.ok(rel.getAttribute('aria-describedby'), '输入框指向错误节点')
  assert.ok(dialogBtn('下一步：配置 Values'), '没有前进到下一步')
  assert.equal(writes.length, 0)

  await act(async () => typeInto(rel, 'my-release'))
  await flush(30)
  assert.ok(!alerts().includes('请填写目标命名空间与 Release 名称'), '输入后红字消失')
  assert.equal(rel.getAttribute('aria-invalid'), null)
  // 不点「下一步」前进：第 2 步会懒加载 monaco（node 里加载不了 .css）
})

test('Stack 向导：必填参数为空点「下一步」，每个缺失参数下面各有红字，不发预检请求；填写后红字消失', async () => {
  const spec = { parameters: [{ name: 'admin_password', label: '管理员密码', type: 'secret', required: true }, { name: 'note', label: '备注', type: 'string' }], steps: [] }
  const detail = { app, charts: [{ id: 'cv1', app_id: 'demo', version: '1.0.0', variant: 'default', package_kind: 'stack', stack_spec: spec }], images: [], releases: [] } as never
  await mountWith(<MarketStackWizard open mode="install" detail={detail} initialCluster="c1" onClose={() => {}} />)
  await flush(60)

  await click(dialogBtn('下一步：预检与 Diff 预览'))
  await flush(40)
  assert.deepEqual(alerts().filter((t) => t.startsWith('请')), ['请填写必填参数：管理员密码'])
  const pw = inputByPh('请输入敏感凭据')
  assert.equal(pw.getAttribute('aria-invalid'), 'true')
  assert.ok(pw.getAttribute('aria-describedby'))
  assert.equal(writes.length, 0, '校验没过不发预检请求')

  await act(async () => typeInto(pw, 'secret'))
  await flush(30)
  assert.deepEqual(alerts().filter((t) => t.startsWith('请')), [])
})
